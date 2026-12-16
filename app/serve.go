package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/download"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/mihomo"
	"github.com/fishman/clashpulse/resources"
	"github.com/fishman/clashpulse/subscriptions"
)

const serviceWorkQueueSize = intentQueueSize + 1

type serviceWorkKind uint8

const (
	workSubscriptionRefresh serviceWorkKind = iota
	workResourceRefresh
	workTunPrepare
)

type serviceWorkRequest struct {
	id      uint64
	kind    serviceWorkKind
	ctx     context.Context
	done    chan struct{}
	command ipc.Command
	ids     []string
}

type serviceWorkResult struct {
	id       uint64
	err      error
	prepared *preparedResourceRefresh
	done     chan struct{}
}

type serviceWorkRecord struct {
	cancel    context.CancelFunc
	jobID     string
	command   ipc.Command
	scheduled bool
	canceled  bool
	tun       bool
}

type preparedResourceRefresh struct {
	plan       *resources.Plan
	profile    []byte
	capability mihomo.Capability
}

func (s *runtimeService) beginServiceIntent(cmd ipc.Command) string {
	jobID := cmd.JobID
	if jobID == "" {
		s.jobID++
		jobID = fmt.Sprintf("job-%d", s.jobID)
	}
	s.snapshot.Jobs = append(s.snapshot.Jobs, core.JobSnapshot{ID: jobID, Kind: string(cmd.Kind), State: "running"})
	s.publish()
	return jobID
}

// endServiceIntent moves the job to the bounded recent outcomes.
func (s *runtimeService) endServiceIntent(jobID, state string) {
	for index, job := range s.snapshot.Jobs {
		if job.ID == jobID {
			s.snapshot.Jobs = append(s.snapshot.Jobs[:index], s.snapshot.Jobs[index+1:]...)
			job.State = state
			if len(s.snapshot.FinishedJobs) == core.MaxFinishedJobs {
				s.snapshot.FinishedJobs = slices.Delete(s.snapshot.FinishedJobs, 0, 1)
			}
			s.snapshot.FinishedJobs = append(s.snapshot.FinishedJobs, job)
			return
		}
	}
}

func (s *runtimeService) finishServiceIntent(jobID string, cmd ipc.Command, err error) {
	if err != nil {
		s.endServiceIntent(jobID, "failed")
		s.reportErrorScoped(string(cmd.Kind), serviceCommandSource(cmd), err)
	} else {
		s.endServiceIntent(jobID, "succeeded")
		s.resolveIssue(string(cmd.Kind), serviceCommandSource(cmd))
	}
	s.publish()
}

func serviceCommandSource(cmd ipc.Command) string {
	switch {
	case cmd.SubscriptionID != "":
		return cmd.SubscriptionID
	case cmd.ResourceID != "":
		return cmd.ResourceID
	default:
		return cmd.FilterID
	}
}

func (s *runtimeService) discardServiceIntent(jobID string) {
	s.endServiceIntent(jobID, "cancelled")
	s.publish()
}

// Preparation can block on download and validation; commit and process mutation stay on the loop.
func (s *runtimeService) prepareResourceRefresh(ctx context.Context, ids []string) (*preparedResourceRefresh, error) {
	defer s.resourceDirty.Store(true)
	intent := s.store.Snapshot()
	profile, err := s.profileForRuntime()
	if s.localProfile == nil && errors.Is(err, subscriptions.ErrNoSnapshot) {
		return s.prepareResourceCache(ctx, intent, ids)
	}
	if err != nil {
		return nil, err
	}
	plan, err := s.registry.StageDue(ctx, intent, download.Auto, ids)
	if err != nil {
		return nil, err
	}
	prepared := &preparedResourceRefresh{plan: plan, profile: profile}
	prepared.capability, _, err = s.runtimeCapability(ctx, true)
	if err != nil {
		_ = plan.Abort()
		return nil, err
	}
	if err := plan.Validate(func(home string, paths map[string]string) error {
		_, renderErr := s.validatedCandidate(ctx, profile, intent, home, paths, prepared.capability)
		return renderErr
	}); err != nil {
		_ = plan.Abort()
		return nil, err
	}
	return prepared, nil
}

func (s *runtimeService) prepareResourceCache(ctx context.Context, intent config.Snapshot, ids []string) (*preparedResourceRefresh, error) {
	home, err := s.registry.ActiveHome()
	if err != nil {
		return nil, err
	}
	var plan *resources.Plan
	if home == "" || len(ids) == 0 {
		plan, err = s.registry.Stage(ctx, intent, download.Auto)
	} else {
		statuses, statusErr := s.registry.Status(intent)
		if statusErr != nil {
			return nil, statusErr
		}
		due := append([]string(nil), ids...)
		for _, status := range statuses {
			if status.Enabled && !status.Validated {
				due = append(due, status.ID)
			}
		}
		plan, err = s.registry.StageDue(ctx, intent, download.Auto, due)
	}
	if err != nil {
		return nil, err
	}
	if err := plan.ValidateResources(); err != nil {
		_ = plan.Abort()
		return nil, err
	}
	return &preparedResourceRefresh{plan: plan}, nil
}

func (s *runtimeService) applyPreparedResourceRefresh(ctx context.Context, prepared *preparedResourceRefresh) error {
	defer s.resourceDirty.Store(true)
	defer prepared.plan.Abort()
	if err := ctx.Err(); err != nil {
		return err
	}
	if prepared.profile != nil && prepared.plan.Changed() {
		return s.applyResourcePlan(ctx, prepared.plan, prepared.profile, prepared.capability, false)
	}
	if _, err := prepared.plan.Commit(); err != nil {
		return err
	}
	return prepared.plan.Finalize()
}

func (s *runtimeService) runServiceWork(ctx context.Context, requests <-chan serviceWorkRequest, results chan<- serviceWorkResult) {
	for {
		select {
		case <-ctx.Done():
			return
		case request := <-requests:
			result := serviceWorkResult{id: request.id, done: request.done}
			switch request.kind {
			case workSubscriptionRefresh:
				_, result.err = s.subs.Refresh(request.ctx, request.command.SubscriptionID)
			case workResourceRefresh:
				result.prepared, result.err = s.prepareResourceRefresh(request.ctx, request.ids)
			case workTunPrepare:
				result.err = s.prepareTun(request.ctx)
			}
			if result.err == nil {
				result.err = request.ctx.Err()
			}
			if result.err != nil && result.prepared != nil {
				_ = result.prepared.plan.Abort()
				result.prepared = nil
			}
			select {
			case results <- result:
				select {
				case <-request.done:
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				if result.prepared != nil {
					_ = result.prepared.plan.Abort()
				}
				return
			}
		}
	}
}

func (s *runtimeService) run(ctx context.Context, startup func(context.Context) error, ready func() error) (result error) {
	serviceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.server.Close()

	processCtx, cancelProcess := context.WithCancel(context.WithoutCancel(serviceCtx))
	s.processCtx = processCtx
	defer cancelProcess()

	unsubscribe := s.store.Subscribe("subscriptions", func(change config.Change) {
		s.subs.CancelChangedSources(change.Before.Subscriptions, change.After.Subscriptions)
		s.offerChange(change)
	})
	defer unsubscribe()
	for _, section := range []string{"app", "mihomo", "monitor", "dns", "tun", "resources", "filters", "services"} {
		unsubscribeSection := s.store.Subscribe(section, s.offerChange)
		defer unsubscribeSection()
	}

	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		s.backgroundErrors <- s.server.Serve(serviceCtx)
	}()
	go func() {
		defer workers.Done()
		s.backgroundErrors <- config.WatchWithResults(serviceCtx, s.configDir, s.store, func(err error) {
			offerLatest(s.configResults, err)
		})
	}()
	workRequests := make(chan serviceWorkRequest, serviceWorkQueueSize)
	tunRequests := make(chan serviceWorkRequest, 1)
	workResults := make(chan serviceWorkResult, serviceWorkQueueSize)
	var workWorkers sync.WaitGroup
	workWorkers.Go(func() { s.runServiceWork(serviceCtx, workRequests, workResults) })
	workWorkers.Go(func() { s.runServiceWork(serviceCtx, tunRequests, workResults) })
	workRecords := make(map[uint64]*serviceWorkRecord)
	var workID uint64
	defer func() {
		if err := s.shutdown(); err != nil {
			result = errors.Join(core.WrapActivation(core.ActivationRollback, err), result)
		}
	}()
	defer func() {
		cancel()
		for _, record := range workRecords {
			record.cancel()
		}
		workWorkers.Wait()
		for {
			select {
			case result := <-workResults:
				if result.prepared != nil {
					_ = result.prepared.plan.Abort()
				}
			default:
				return
			}
		}
	}()
	defer func() {
		cancel()
		_ = s.server.Close()
		workers.Wait()
	}()
	go s.runNotifications(serviceCtx)
	defer func() {
		cancel()
		<-s.notificationDone
	}()

	queueWork := func(kind serviceWorkKind, cmd ipc.Command, jobID string, ids []string, scheduled bool) {
		workID++
		workCtx, stopWork := context.WithCancel(serviceCtx)
		request := serviceWorkRequest{id: workID, kind: kind, ctx: workCtx, done: make(chan struct{}), command: cmd, ids: ids}
		tunWork := kind == workTunPrepare
		record := &serviceWorkRecord{cancel: stopWork, jobID: jobID, command: cmd, scheduled: scheduled, tun: tunWork}
		workRecords[workID] = record
		requests := workRequests
		if tunWork {
			requests = tunRequests
		}
		select {
		case requests <- request:
		default:
			delete(workRecords, workID)
			stopWork()
			err := fmt.Errorf("clashpulse: background work queue is full")
			if jobID != "" {
				s.finishServiceIntent(jobID, cmd, err)
			} else {
				s.reportError(core.KindResource, err)
			}
		}
	}
	// Tun work survives other commands because a polkit dialog may stay open;
	// it is canceled only when the TUN intent is withdrawn.
	cancelWork := func(tun bool) {
		for _, record := range workRecords {
			if !record.canceled && record.tun == tun {
				record.canceled = true
				record.cancel()
			}
		}
	}
	cancelWithdrawnTun := func() {
		if !s.store.Snapshot().Tun.Enabled {
			cancelWork(true)
		}
	}
	tunPending := func() bool {
		for _, record := range workRecords {
			if record.tun && !record.canceled {
				return true
			}
		}
		return false
	}
	finishWork := func(result serviceWorkResult) {
		record, ok := workRecords[result.id]
		if !ok {
			if result.prepared != nil {
				_ = result.prepared.plan.Abort()
			}
			close(result.done)
			return
		}
		delete(workRecords, result.id)
		record.cancel()
		if record.canceled {
			if result.prepared != nil {
				_ = result.prepared.plan.Abort()
			}
			if record.tun && !s.store.Snapshot().Tun.Enabled {
				// Prepare may have written its copy after the disable revoked it.
				if err := s.tun.revoke(); err != nil {
					s.reportError(string(ipc.CommandAuthorizeTun), err)
				}
			}
			if record.jobID != "" {
				s.discardServiceIntent(record.jobID)
			}
		} else {
			err := result.err
			if result.prepared != nil {
				err = s.applyPreparedResourceRefresh(serviceCtx, result.prepared)
			}
			if record.tun {
				// Work prepared for the runtime being replaced must not restart
				// Mihomo without TUN afterwards.
				cancelWork(false)
				err = s.runOperation(serviceCtx, ipc.CommandAuthorizeTun, func(ctx context.Context) error { return s.finishTunPrepare(ctx, result.err) })
			}
			if record.jobID != "" {
				s.finishServiceIntent(record.jobID, record.command, err)
			} else if record.scheduled {
				if err != nil {
					s.reportError(core.KindResource, err)
				} else {
					s.completeScheduledResourceRefresh()
					s.publish()
				}
				s.subScheduler.WakeResources()
			}
		}
		close(result.done)
	}
	startIntent := func(cmd ipc.Command) {
		var jobID string
		switch cmd.Kind {
		case ipc.CommandRefreshSubscription:
			jobID = s.beginServiceIntent(cmd)
			queueWork(workSubscriptionRefresh, cmd, jobID, nil, false)
		case ipc.CommandRefreshResource:
			jobID = s.beginServiceIntent(cmd)
			if !configuredResource(s.store.Snapshot(), cmd.ResourceID) {
				s.finishServiceIntent(jobID, cmd, fmt.Errorf("resource is not configured"))
				return
			}
			queueWork(workResourceRefresh, cmd, jobID, []string{cmd.ResourceID}, false)
		case ipc.CommandRefreshFilter:
			jobID = s.beginServiceIntent(cmd)
			resourceID := resourceForFilter(s.store.Snapshot(), cmd.FilterID)
			if resourceID == "" {
				s.finishServiceIntent(jobID, cmd, fmt.Errorf("filter is not configured"))
				return
			}
			queueWork(workResourceRefresh, cmd, jobID, []string{resourceID}, false)
		case ipc.CommandAuthorizeTun:
			jobID = s.beginServiceIntent(cmd)
			switch {
			case !s.store.Snapshot().Tun.Enabled:
				s.finishServiceIntent(jobID, cmd, errTunNotEnabled)
			case tunPending():
				// The open authorization already answers this request.
				s.finishServiceIntent(jobID, cmd, nil)
			default:
				queueWork(workTunPrepare, cmd, jobID, nil, false)
			}
		default:
			cancelWork(false)
			s.runIntent(serviceCtx, cmd)
			cancelWithdrawnTun()
			if s.tunPrepareRequested {
				s.tunPrepareRequested = false
				if !tunPending() {
					authorize := ipc.Command{Kind: ipc.CommandAuthorizeTun}
					queueWork(workTunPrepare, authorize, s.beginServiceIntent(authorize), nil, false)
				}
			}
		}
	}
	if startup != nil {
		select {
		case <-s.server.Ready():
		case err := <-s.backgroundErrors:
			if err == nil {
				err = errors.New("local IPC service stopped before startup")
			}
			return core.WrapActivation(core.ActivationStateCommit, err)
		case <-serviceCtx.Done():
			return core.WrapActivation(core.ActivationStateCommit, serviceCtx.Err())
		}
	}
	if startup != nil {
		if err := startup(serviceCtx); err != nil {
			return err
		}
	}
	if s.controller == nil {
		s.showDeclared(serviceCtx)
		s.publish()
	}
	if err := s.subScheduler.Start(serviceCtx); err != nil {
		return err
	}
	defer s.subScheduler.Stop()
	if startup != nil {
		select {
		case <-s.exited:
			return core.WrapActivation(core.ActivationControllerReadiness, errors.New("mihomo exited before readiness announcement"))
		default:
		}
		if ready != nil {
			if err := ready(); err != nil {
				return core.WrapActivation(core.ActivationStateCommit, err)
			}
		}
	}
	for {
		select {
		case <-serviceCtx.Done():
			return nil
		case err := <-s.backgroundErrors:
			if serviceCtx.Err() != nil {
				return nil
			}
			if err != nil {
				return err
			}
			return fmt.Errorf("clashpulse: service stopped unexpectedly")
		case err := <-s.configResults:
			if err != nil {
				s.reportError("config_reload", err)
			} else if s.resolveIssue("config_reload", "") {
				s.publish()
			}
		case err := <-s.configErrors:
			s.reportError("config", err)
		case err := <-s.notificationErrors:
			if err != nil {
				s.reportError("notification", fmt.Errorf("desktop notification unavailable"))
			} else if s.resolveIssue("notification", "") {
				s.publish()
			}
		case change := <-s.changes:
			cancelWork(false)
			if err := s.runOperation(serviceCtx, "", func(operationCtx context.Context) error { return s.applyChange(operationCtx, change) }); err != nil {
				s.reportError("config", err)
			}
			cancelWithdrawnTun()
		case <-s.stateChanged:
			s.reconcileSubscriptionFailures(s.subs.List())
			s.publish()
		case cmd := <-s.intents:
			startIntent(cmd)
		case ids := <-s.resourceRefresh:
			queueWork(workResourceRefresh, ipc.Command{}, "", ids, true)
		case result := <-workResults:
			finishWork(result)
		case <-s.exited:
			cancelWork(false)
			s.exited = nil
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			if err := s.proxy.Restore(cleanup); err != nil {
				s.reportError("system_proxy", err)
			} else {
				s.proxyActive = false
			}
			_ = s.stopMonitorAndProcess(cleanup)
			stop()
			if s.foreground {
				return core.WrapActivation(core.ActivationProcessStart, errors.New("mihomo child exited unexpectedly"))
			}
			s.reportError("mihomo", fmt.Errorf("mihomo child exited unexpectedly"))
		case batch := <-s.batches:
			s.acceptBatch(serviceCtx, batch)
		case batch := <-s.streamBatches:
			s.acceptBatch(serviceCtx, batch)
		case batch := <-s.serviceBatches:
			s.applyServiceBatch(serviceCtx, batch)
		}
	}
}

func offerLatest[T any](ch chan T, value T) {
	select {
	case ch <- value:
	default:
		select {
		case <-ch:
		default:
		}
		select {
		case ch <- value:
		default:
		}
	}
}
