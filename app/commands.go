package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/mihomo"
	"github.com/fishman/clashpulse/monitor"
	"github.com/fishman/clashpulse/subscriptions"
)

func opaqueID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

func (s *runtimeService) runIntent(ctx context.Context, cmd ipc.Command) {
	s.jobID++
	jobID := fmt.Sprintf("job-%d", s.jobID)
	s.snapshot.Jobs = append(s.snapshot.Jobs, core.JobSnapshot{ID: jobID, Kind: string(cmd.Kind), State: "running"})
	s.publish()
	err := s.runOperation(ctx, cmd.Kind, func(operationCtx context.Context) error { return s.execute(operationCtx, cmd) })
	for index, job := range s.snapshot.Jobs {
		if job.ID == jobID {
			s.snapshot.Jobs = append(s.snapshot.Jobs[:index], s.snapshot.Jobs[index+1:]...)
			break
		}
	}
	if err != nil {
		s.reportErrorScoped(string(cmd.Kind), serviceCommandSource(cmd), err)
	} else {
		s.resolveIssue(string(cmd.Kind), serviceCommandSource(cmd))
	}
	s.publish()
}

func (s *runtimeService) execute(ctx context.Context, cmd ipc.Command) error {
	switch cmd.Kind {
	case ipc.CommandStart:
		if s.controller != nil {
			return nil
		}
		return s.start(ctx)
	case ipc.CommandStop:
		// stop clears the desktop proxy it applied; the user's setting stays,
		// so the next start points the desktop at Mihomo again.
		return s.stop(ctx)
	case ipc.CommandRestart:
		s.forceRestart = true
		defer func() { s.forceRestart = false }()
		return s.start(ctx)
	case ipc.CommandReloadConfiguration:
		next, err := s.reloadConfig()
		if err != nil {
			return err
		}
		change := config.NewStore(s.lastAppliedSettings).Replace(next)
		if len(change.Sections) != 0 {
			return s.applyChange(ctx, change)
		}
		if s.controller != nil {
			return s.start(ctx)
		}
		return nil
	case ipc.CommandUpdateConfiguration:
		return s.patchSettings(ctx, cmd.Config)
	case ipc.CommandRefreshSubscription:
		_, err := s.subs.Refresh(ctx, cmd.SubscriptionID)
		return err
	case ipc.CommandActivateSubscription:
		err := s.subs.Activate(ctx, cmd.SubscriptionID)
		s.activationBackup = nil
		if s.localProfile != nil && (err == nil || errors.Is(err, subscriptions.ErrActivationCleanupPending)) {
			localPath := s.generatedPath
			s.localProfile, s.generatedPath = nil, ""
			if removeErr := os.Remove(localPath); removeErr != nil && !os.IsNotExist(removeErr) {
				return core.WrapActivation(core.ActivationStateCommit, removeErr)
			}
		}
		if errors.Is(err, subscriptions.ErrActivationCleanupPending) {
			s.subScheduler.WakeResources()
		}
		if err != nil {
			return err
		}
		s.subScheduler.WakeResources()
		return nil
	case ipc.CommandPutSubscription:
		return s.putSubscription(ctx, cmd.SubscriptionID, cmd.Subscription)
	case ipc.CommandDeleteSubscription:
		return s.editUserFile(ctx, "subscriptions.toml", func(path string, current config.Snapshot) error {
			return config.DeleteSubscription(path, current, cmd.SubscriptionID)
		})
	case ipc.CommandPutResource:
		return s.putResource(ctx, cmd.ResourceID, cmd.Resource)
	case ipc.CommandPutFilter:
		return s.putFilter(ctx, cmd.FilterID, cmd.Filter)
	case ipc.CommandSetDNSRouting:
		return s.setDNSRouting(ctx, cmd.DNSRouting)
	case ipc.CommandRefreshResource:
		if !configuredResource(s.store.Snapshot(), cmd.ResourceID) {
			return fmt.Errorf("resource is not configured")
		}
		return s.refreshResourceIDs(ctx, []string{cmd.ResourceID})
	case ipc.CommandRefreshFilter:
		resourceID := resourceForFilter(s.store.Snapshot(), cmd.FilterID)
		if resourceID == "" {
			return fmt.Errorf("filter is not configured")
		}
		return s.refreshResourceIDs(ctx, []string{resourceID})
	case ipc.CommandFocusGroup:
		return s.focusGroup(ctx, cmd.GroupID)
	case ipc.CommandManualProbe:
		if s.monitor == nil {
			return fmt.Errorf("monitor is unavailable")
		}
		group, ok := s.groups[cmd.GroupID]
		if !ok {
			return fmt.Errorf("group is unavailable")
		}
		return s.monitor.Request(group.Name)
	case ipc.CommandStreamProbe:
		if s.monitor == nil {
			return fmt.Errorf("monitor is unavailable")
		}
		return s.monitor.RequestStream()
	case ipc.CommandSelectGroup:
		group, ok := s.groups[cmd.GroupID]
		proxy, found := s.proxies[cmd.ChoiceID]
		if s.controller == nil || !ok || !found || !selectorType(group.Type) {
			return fmt.Errorf("selection is unavailable")
		}
		if serviceID, ok := mihomo.ServiceGroupFor(group.Name); ok {
			if !slices.Contains(group.Proxies, proxy) {
				return fmt.Errorf("proxy is not a member of this group")
			}
			return s.selectServiceGroup(ctx, serviceID, group, proxy)
		}
		eligible := false
		for _, member := range group.Proxies {
			if member == proxy {
				eligible = true
				break
			}
		}
		if !eligible {
			return fmt.Errorf("proxy is not a member of this group")
		}
		if err := s.persistGroupAutomation(cmd.GroupID, false); err != nil {
			return err
		}
		if err := s.controller.Select(ctx, group.Name, proxy); err != nil {
			return err
		}
		s.manualOverride[cmd.GroupID], s.automation[cmd.GroupID] = true, false
		s.storeGroup(group, func(st *groupState) { st.Automation, st.Selected, st.Node = false, proxy, proxy })
		return s.refreshGroups(ctx)
	case ipc.CommandSetAutomation:
		group, ok := s.groups[cmd.GroupID]
		if !ok || !selectorType(group.Type) {
			return fmt.Errorf("group does not support automation")
		}
		if _, service := mihomo.ServiceGroupFor(group.Name); service {
			return errServiceGroupAutomation
		}
		return s.setGroupAutomation(cmd.GroupID, cmd.Automation.Enabled)
	case ipc.CommandSetAutoFastest:
		// One settings write: per-group writes would each restart the monitor
		// and discard its probe history.
		managed := make([]string, 0, len(s.groups))
		for id, group := range s.groups {
			if latencyManaged(group) {
				managed = append(managed, id)
			}
		}
		groups := slices.DeleteFunc(slices.Clone(s.store.Snapshot().Monitor.AutomatedGroups), func(id string) bool { return slices.Contains(managed, id) })
		change := config.SettingsPatch{}
		if cmd.Automation.Enabled {
			groups = append(groups, managed...)
			on, policy := true, monitor.SwitchLowestLatency
			change.MonitorEnabled, change.MonitorSwitchPolicy = &on, &policy
		}
		change.MonitorAutomatedGroups = &groups
		return s.applySettings(ctx, change)
	case ipc.CommandSetService:
		return s.setService(ctx, cmd.Service)
	case ipc.CommandCheckService:
		return s.checkService(cmd.ServiceID)
	case ipc.CommandShow:
		s.snapshot.ShowRevision++
		return nil
	case ipc.CommandTestNotification:
		// A pending test already covers this request.
		select {
		case s.testNotifications <- struct{}{}:
		default:
		}
		return nil
	default:
		return fmt.Errorf("unsupported command")
	}
}

// setGroupAutomation persists a group's automation opt-in; enabling it also
// ends a manual override.
func (s *runtimeService) setGroupAutomation(groupID string, enabled bool) error {
	if s.automation[groupID] == enabled && !s.manualOverride[groupID] {
		return nil
	}
	if err := s.persistGroupAutomation(groupID, enabled); err != nil {
		return err
	}
	s.automation[groupID] = enabled
	s.storeAutomation(s.groups[groupID], enabled)
	if enabled {
		s.manualOverride[groupID] = false
	}
	return nil
}

// autoFastest reports whether every managed select group is switched to its
// lowest-latency proxy automatically.
func (s *runtimeService) autoFastest(settings config.Monitor) bool {
	if !settings.Enabled || settings.SwitchPolicy != monitor.SwitchLowestLatency {
		return false
	}
	managed := false
	for id, group := range s.groups {
		if !latencyManaged(group) {
			continue
		}
		if !s.automation[id] || s.manualOverride[id] {
			return false
		}
		managed = true
	}
	return managed
}

func (s *runtimeService) persistGroupAutomation(groupID string, enabled bool) error {
	path := filepath.Join(s.configDir, "config.toml")
	if err := config.PatchAutomation(path, s.store.Snapshot(), groupID, enabled); err != nil {
		return err
	}
	_, err := s.reloadConfig()
	return err
}

func (s *runtimeService) reloadConfig() (config.Snapshot, error) {
	next, err := config.Load(s.configDir)
	if err != nil {
		return config.Snapshot{}, err
	}
	s.store.Replace(next)
	return next, nil
}

func configuredResource(snapshot config.Snapshot, id string) bool {
	for _, item := range snapshot.Resources {
		if item.ID == id && item.Enabled {
			return true
		}
	}
	return false
}
func resourceForFilter(snapshot config.Snapshot, id string) string {
	for _, item := range snapshot.Filters {
		if item.ID == id && item.Enabled {
			return item.Resource
		}
	}
	return ""
}

func (s *runtimeService) patchSettings(ctx context.Context, patch *ipc.ConfigPatch) error {
	if patch == nil {
		return fmt.Errorf("empty configuration patch")
	}
	change := config.SettingsPatch{
		Binary:                       patch.Binary,
		SystemProxyEnabled:           patch.SystemProxyEnabled,
		DNSListen:                    patch.DNSListen,
		MihomoURLTestInterval:        durationPatch(patch.URLTestIntervalSeconds, time.Second),
		MihomoURLTestTolerance:       durationPatch(patch.URLTestToleranceMillis, time.Millisecond),
		MihomoMixedPort:              intPatch(patch.MixedPort),
		MihomoMode:                   patch.ProxyMode,
		MonitorEnabled:               patch.MonitorEnabled,
		MonitorTestURL:               patch.MonitorTestURL,
		MonitorSwitchPolicy:          patch.MonitorSwitchPolicy,
		MonitorStreamURL:             patch.MonitorStreamURL,
		MonitorStreamInterval:        durationPatch(patch.MonitorStreamIntervalSeconds, time.Second),
		MonitorInterval:              durationPatch(patch.MonitorIntervalSeconds, time.Second),
		MonitorTimeout:               durationPatch(patch.MonitorTimeoutMillis, time.Millisecond),
		MonitorConcurrency:           intPatch(patch.MonitorConcurrency),
		MonitorThreshold:             durationPatch(patch.MonitorThresholdMillis, time.Millisecond),
		AlertThreshold:               durationPatch(patch.AlertThresholdMillis, time.Millisecond),
		MonitorConsecutiveBadSamples: intPatch(patch.MonitorConsecutiveBadSamples),
		MonitorWindowSize:            intPatch(patch.MonitorWindowSize),
		MonitorMinCandidateSamples:   intPatch(patch.MonitorMinCandidateSamples),
		MonitorMaxFailures:           intPatch(patch.MonitorMaxFailures),
		MonitorMinImprovement:        durationPatch(patch.MonitorMinImprovementMillis, time.Millisecond),
		MonitorCooldown:              durationPatch(patch.MonitorCooldownSeconds, time.Second),
		MonitorJitter:                durationPatch(patch.MonitorJitterMillis, time.Millisecond),
		TunEnabled:                   patch.TunEnabled,
		TunStack:                     patch.TunStack,
		TunDNSMode:                   patch.TunDNSMode,
	}
	if err := s.applySettings(ctx, change); err != nil {
		return err
	}
	// Only a user's enable may prompt; the service loop runs Prepare off-loop.
	if patch.TunEnabled != nil && *patch.TunEnabled && !s.tunActive && (s.controller == nil || s.tunPrivilege != core.TunPrivilegeReady) {
		s.tunPrepareRequested = true
	}
	return nil
}

// applySettings writes change to config.toml and applies it transactionally;
// a failed apply restores the previous file and settings.
func (s *runtimeService) applySettings(ctx context.Context, change config.SettingsPatch) error {
	current := s.lastAppliedSettings
	path := filepath.Join(s.configDir, "config.toml")
	previous, readErr := os.ReadFile(path)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	restore := func() error {
		if readErr == nil {
			return config.Write(path, previous)
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := config.PatchSettings(path, current, change); err != nil {
		return err
	}
	updated, err := s.reloadConfig()
	if err == nil {
		transition := config.NewStore(s.lastAppliedSettings).Replace(updated)
		err = s.applyChange(ctx, transition)
	}
	if err != nil {
		rollbackErr := restore()
		s.store.Replace(current)
		if rollbackErr != nil {
			return errors.Join(err, fmt.Errorf("clashpulse: restore previous user config: %w", rollbackErr))
		}
		return err
	}
	return nil
}

func (s *runtimeService) applyChange(ctx context.Context, _ config.Change) (result error) {
	change := config.NewStore(s.lastAppliedSettings).Replace(s.store.Snapshot())
	if len(change.Sections) == 0 {
		return nil
	}
	restoreBefore := func(cause error) error {
		s.store.Replace(change.Before)
		if err := s.syncSubscriptions(change.Before); err != nil {
			return errors.Join(cause, fmt.Errorf("clashpulse: restore prior subscriptions: %w", err))
		}
		return cause
	}
	needsRender, tunChanged := false, false
	monitorChanged, proxyChanged := false, false
	for _, section := range change.Sections {
		switch section {
		case "mihomo", "resources", "dns", "filters":
			needsRender = true
		case "tun":
			needsRender, tunChanged = true, true
		case "monitor":
			monitorChanged = true
		case "app":
			proxyChanged = true
		}
	}
	// Probe slots and service groups are rendered only when in use.
	if !slices.Equal(serviceRenderKey(change.Before), serviceRenderKey(change.After)) {
		needsRender = true
	}
	if monitorChanged {
		if err := monitorPolicy(change.After.Monitor).Validate(); err != nil {
			return restoreBefore(fmt.Errorf("config.toml: monitor.interval: %w", err))
		}
	}
	if monitorChanged && s.controller != nil {
		for _, id := range change.After.Monitor.AutomatedGroups {
			group, ok := s.groups[id]
			if !ok || !selectorType(group.Type) {
				return restoreBefore(fmt.Errorf("config.toml: monitor.automated_groups: group %q is not a managed select group", id))
			}
		}
	}
	targetSubscriptions := make(map[string]bool, len(change.After.Subscriptions))
	for _, item := range change.After.Subscriptions {
		targetSubscriptions[item.ID] = true
	}
	for _, entry := range s.subs.List() {
		if entry.Active && !targetSubscriptions[entry.ID] {
			return restoreBefore(fmt.Errorf("clashpulse: active subscription %q cannot be removed before a validated replacement is activated", entry.ID))
		}
	}
	if change.Before.Tun.Enabled && !change.After.Tun.Enabled {
		// Disabling never leaves the privileged copy behind, even when the
		// restart without TUN failed.
		defer func() {
			if err := s.tun.revoke(); err != nil {
				result = errors.Join(result, fmt.Errorf("clashpulse: revoke TUN privilege: %w", err))
			}
			s.tunPrivilege, s.tunFailure = core.TunPrivilegeMissing, ""
			s.publish()
		}()
	}

	priorAutomation := maps.Clone(s.automation)
	priorManual := maps.Clone(s.manualOverride)
	runtimeBefore := runtimeBackup{
		generated: append([]byte(nil), s.generated...), cap: s.cap, home: s.resourceHome,
		proxyActive: s.proxyActive, running: s.controller != nil, selected: selectedGroups(s.groups), overrides: append([]core.ConfigOverrideSnapshot(nil), s.configOverrides...),
	}
	runtimeAttempted, proxyAttempted := false, false
	revert := func(cause error) error {
		s.automation, s.manualOverride = priorAutomation, priorManual
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		rollbackErrors := []error{restoreBefore(cause)}
		rollbackFailed := false
		if runtimeAttempted {
			if err := s.applyCandidate(rollbackCtx, runtimeBefore.generated, runtimeBefore.cap, runtimeBefore.home); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("clashpulse: restore prior runtime: %w", err))
				rollbackFailed = true
			}
			if err := s.restoreSelections(rollbackCtx, runtimeBefore.selected); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("clashpulse: restore prior selections: %w", err))
				rollbackFailed = true
			}
		}
		if runtimeAttempted || proxyAttempted {
			var err error
			if runtimeBefore.proxyActive {
				err = s.applySystemProxy(rollbackCtx)
			} else {
				err = s.proxy.Restore(rollbackCtx)
			}
			if err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("clashpulse: roll back system proxy: %w", err))
				rollbackFailed = true
			} else {
				s.proxyActive = runtimeBefore.proxyActive
			}
		}
		if monitorChanged && !runtimeAttempted && s.controller != nil && s.monitor == nil {
			if err := s.refreshGroups(rollbackCtx); err != nil {
				rollbackErrors = append(rollbackErrors, fmt.Errorf("clashpulse: restore prior monitor: %w", err))
				rollbackFailed = true
			}
		}
		if runtimeAttempted {
			if !rollbackFailed && s.controller != nil && bytes.Equal(s.generated, runtimeBefore.generated) && s.cap == runtimeBefore.cap && s.resourceHome == runtimeBefore.home {
				s.commitOverrideReport(runtimeBefore.overrides)
			} else {
				s.configReportPending = true
				s.publish()
			}
		}
		return errors.Join(rollbackErrors...)
	}
	if monitorChanged {
		next := make(map[string]bool, len(change.After.Monitor.AutomatedGroups))
		for _, id := range change.After.Monitor.AutomatedGroups {
			next[id] = true
			if !s.automation[id] {
				s.manualOverride[id] = false
			}
		}
		for id, group := range s.groups {
			if next[id] != s.automation[id] {
				s.storeAutomation(group, next[id])
			}
		}
		s.automation = next
	}
	if s.controller != nil && needsRender {
		runtimeAttempted = true
		// A newly requested TUN is activated after commit, so its failure
		// cannot revert the saved intent.
		s.tunHold = change.After.Tun.Enabled && !s.tunActive
		// The log is a start-time attachment, so an otherwise identical config
		// still needs a new process to open or close it.
		if change.Before.Mihomo.DebugLog != change.After.Mihomo.DebugLog {
			s.forceRestart = true
		}
		err := s.start(ctx)
		s.forceRestart = false
		s.tunHold = false
		if err != nil {
			return revert(err)
		}
	}
	if s.controller != nil && monitorChanged {
		s.stopMonitorLoop()
		if err := s.refreshGroups(ctx); err != nil {
			return revert(err)
		}
	}
	if s.controller != nil && proxyChanged && s.proxyActive != change.After.App.SystemProxy.Enabled {
		proxyAttempted = true
		var err error
		if change.After.App.SystemProxy.Enabled {
			err = s.applySystemProxy(ctx)
		} else {
			err = s.proxy.Restore(ctx)
		}
		if err != nil {
			return revert(err)
		}
		s.proxyActive = change.After.App.SystemProxy.Enabled
	}
	var deletionErr error
	if err := s.syncSubscriptions(change.After); err != nil {
		if !errors.Is(err, errSubscriptionDeletionCommitted) {
			return revert(err)
		}
		deletionErr = err
	}
	for _, section := range change.Sections {
		if section == "resources" {
			s.resourceDirty.Store(true)
			s.subScheduler.WakeResources()
			break
		}
	}
	s.lastAppliedSettings = change.After
	s.updateServicePlan()
	s.resolveIssue("config", "")
	if deletionErr != nil && s.configErrors != nil {
		offerLatest(s.configErrors, deletionErr)
	}
	s.publish()
	if tunChanged && change.After.Tun.Enabled && !s.tunActive && s.controller != nil {
		// A failure is reported through the TUN state; the intent stays saved.
		_ = s.activateTun(ctx)
	}
	return nil
}

func (s *runtimeService) acceptBatch(ctx context.Context, batch monitor.Batch) {
	for _, sample := range batch.Samples {
		id := opaqueID(sample.Proxy)
		for index := range s.snapshot.Proxies {
			if s.snapshot.Proxies[index].ID != id || s.snapshot.Proxies[index].GroupID != opaqueID(sample.Group) {
				continue
			}
			snapshot := &s.snapshot.Proxies[index]
			snapshot.LatencyMillis = sample.Latency.Milliseconds()
			snapshot.FinishedAt = sample.FinishedAt.Unix()
			switch sample.Outcome {
			case monitor.OutcomeSuccess:
				snapshot.Outcome = "success"
			case monitor.OutcomeTimeout:
				snapshot.Outcome = "timeout"
			default:
				snapshot.Outcome = "error"
			}
			break
		}
	}
	for _, item := range batch.Stability {
		id, groupID := opaqueID(item.Proxy), opaqueID(item.Group)
		for index := range s.snapshot.Proxies {
			snapshot := &s.snapshot.Proxies[index]
			if snapshot.ID != id || snapshot.GroupID != groupID {
				continue
			}
			snapshot.MedianMillis, snapshot.JitterMillis = item.Stability.Median.Milliseconds(), item.Stability.Jitter.Milliseconds()
			snapshot.Samples, snapshot.Failures = item.Stability.Samples, item.Stability.Failures
			break
		}
	}
	for _, item := range batch.StreamStability {
		id := opaqueID(item.Proxy)
		for index := range s.snapshot.Proxies {
			if snapshot := &s.snapshot.Proxies[index]; snapshot.ID == id {
				snapshot.StreamSamples, snapshot.StreamCompleted, snapshot.StreamKBps = item.Samples, item.Completed, item.MedianThroughput/1024
			}
		}
	}
	for _, sample := range batch.Streams {
		if !sample.Completed() {
			s.appendDiagnostic(diagnosticEvent{Severity: "warning", Kind: "stream_probe", SourceID: opaqueID(sample.Proxy), Message: "stream.outcome." + string(sample.Outcome), At: sample.FinishedAt})
		}
	}
	settings := s.store.Snapshot().Monitor
	threshold := settings.AlertThreshold
	high, fast := allMeasuredSlow(s.snapshot.Groups, s.snapshot.Proxies, threshold, time.Now(), settings.Interval)
	if !settings.Enabled {
		s.alertHigh, high, fast = false, false, false
	}
	if fast {
		s.alertHigh = false
	}
	if high && !s.alertHigh {
		s.alertHigh = true
		select {
		case s.notifications <- threshold:
		default:
		}
	}
	for _, decision := range batch.Decisions {
		if !decision.Switch || s.controller == nil {
			continue
		}
		groupID := ""
		for key, group := range s.groups {
			if group.Name == decision.Group {
				groupID = key
				break
			}
		}
		if groupID == "" || !s.automation[groupID] || s.manualOverride[groupID] {
			continue
		}
		group := s.groups[groupID]
		if group.Selected != decision.Old {
			continue
		}
		if err := s.controller.Select(ctx, group.Name, decision.New); err != nil {
			s.reportError("switch", err)
			continue
		}
		if decision.LowerLatency {
			select {
			case s.improvementNotifications <- struct{}{}:
			default:
			}
		}
		s.lastSwitch[groupID] = time.Now()
		event := core.SwitchSnapshot{GroupID: groupID, OldID: opaqueID(decision.Old), NewID: opaqueID(decision.New), Reason: decision.Reason, At: time.Now().Unix()}
		for _, sample := range decision.Evidence {
			if sample.Proxy != decision.Old && sample.Proxy != decision.New {
				continue
			}
			outcome := "error"
			if sample.Outcome == monitor.OutcomeSuccess {
				outcome = "success"
			} else if sample.Outcome == monitor.OutcomeTimeout {
				outcome = "timeout"
			}
			event.Evidence = append(event.Evidence, core.ProbeSnapshot{ProxyID: opaqueID(sample.Proxy), FinishedAt: sample.FinishedAt.Unix(), LatencyMillis: sample.Latency.Milliseconds(), Outcome: outcome})
		}
		sort.Slice(event.Evidence, func(i, j int) bool { return event.Evidence[i].FinishedAt < event.Evidence[j].FinishedAt })
		for _, sample := range decision.Streams {
			event.StreamEvidence = append(event.StreamEvidence, core.StreamProbeSnapshot{ProxyID: opaqueID(sample.Proxy), FinishedAt: sample.FinishedAt.Unix(), Outcome: string(sample.Outcome), KBps: sample.Throughput() / 1024})
		}
		sort.Slice(event.StreamEvidence, func(i, j int) bool { return event.StreamEvidence[i].FinishedAt < event.StreamEvidence[j].FinishedAt })
		s.snapshot.Switches = append(s.snapshot.Switches, event)
		if len(s.snapshot.Switches) > 16 {
			s.snapshot.Switches = append([]core.SwitchSnapshot(nil), s.snapshot.Switches[len(s.snapshot.Switches)-16:]...)
		}
		if err := s.refreshGroups(ctx); err != nil {
			s.reportError("switch", err)
		}
	}
	s.updateServicePlan()
	s.publish()
}

func allMeasuredSlow(groups []core.GroupSnapshot, proxies []core.ProxySnapshot, threshold time.Duration, now time.Time, interval time.Duration) (bool, bool) {
	allHigh, anyFast, observed := true, false, false
	maxAge := interval
	if interval <= 24*time.Hour {
		maxAge = 2*interval + 5*time.Second
	}
	for _, group := range groups {
		if group.Type != "Selector" && group.Type != "select" && group.Type != "URLTest" && group.Type != "url-test" {
			continue
		}
		for _, id := range group.Proxies {
			observed = true
			found := false
			for _, proxy := range proxies {
				if proxy.GroupID != group.ID || proxy.ID != id {
					continue
				}
				found = true
				finished := time.Unix(proxy.FinishedAt, 0)
				if proxy.Outcome != "success" || proxy.LatencyMillis <= 0 || proxy.FinishedAt <= 0 || finished.After(now) || now.Sub(finished) > maxAge {
					allHigh = false
				} else if time.Duration(proxy.LatencyMillis)*time.Millisecond <= threshold {
					allHigh, anyFast = false, true
				}
				break
			}
			if !found {
				allHigh = false
			}
		}
	}
	return observed && allHigh, anyFast
}

func (s *runtimeService) runNotifications(ctx context.Context) {
	defer close(s.notificationDone)
	send := s.notify
	if send == nil {
		send = notifyDesktop
	}
	deliver := func(notification desktopNotification) {
		if err := send(notification); err != nil {
			select {
			case s.notificationErrors <- err:
			default:
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case threshold := <-s.notifications:
			if ctx.Err() != nil {
				return
			}
			deliver(slowConnectionsNotification(threshold))
		case <-s.improvementNotifications:
			if ctx.Err() != nil {
				return
			}
			deliver(lowerLatencyNotification())
		case <-s.testNotifications:
			if ctx.Err() != nil {
				return
			}
			// The service clears a reported notification issue on a nil result.
			offerLatest(s.notificationErrors, send(testNotification()))
		}
	}
}

// intPatch and durationPatch convert an optional IPC wire value to the typed
// settings patch, keeping nil as "unchanged".
func intPatch(value *uint32) *int {
	if value == nil {
		return nil
	}
	converted := int(*value)
	return &converted
}

func durationPatch(value *uint32, unit time.Duration) *time.Duration {
	if value == nil {
		return nil
	}
	converted := time.Duration(*value) * unit
	return &converted
}
