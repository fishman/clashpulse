package ipc

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/download"
	"github.com/fishman/clashpulse/monitor"
	"github.com/fishman/clashpulse/services"
)

const (
	// ProtocolVersion is negotiated in the first frame on every connection.
	ProtocolVersion uint16 = 16
	// MaxFrameSize bounds both incoming and outgoing JSON frames.
	MaxFrameSize = 1 << 20
)

var (
	ErrIncompatibleVersion = errors.New("ipc: incompatible protocol version")
	ErrUnsupportedPlatform = errors.New("ipc: local transport is not supported on this platform")
	ErrSnapshotTooLarge    = errors.New("ipc: snapshot exceeds protocol bounds")
	requestIDPattern       = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	stableIDPattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
)

type CommandKind string

const (
	CommandStart                CommandKind = "start"
	CommandStop                 CommandKind = "stop"
	CommandRestart              CommandKind = "restart"
	CommandReloadConfiguration  CommandKind = "reload_configuration"
	CommandUpdateConfiguration  CommandKind = "update_configuration"
	CommandManualProbe          CommandKind = "manual_probe"
	CommandFocusGroup           CommandKind = "focus_group"
	CommandSelectGroup          CommandKind = "select_group"
	CommandSetAutomation        CommandKind = "set_automation"
	CommandRefreshSubscription  CommandKind = "refresh_subscription"
	CommandActivateSubscription CommandKind = "activate_subscription"
	CommandDeleteSubscription   CommandKind = "delete_subscription"
	CommandPutSubscription      CommandKind = "put_subscription"
	CommandRefreshResource      CommandKind = "refresh_resource"
	CommandRefreshFilter        CommandKind = "refresh_filter"
	CommandPutResource          CommandKind = "put_resource"
	CommandPutFilter            CommandKind = "put_filter"
	CommandSetDNSRouting        CommandKind = "set_dns_routing"
	CommandTestNotification     CommandKind = "test_notification"
	CommandAuthorizeTun         CommandKind = "authorize_tun"
	// CommandSetAutoFastest turns automatic switching to the lowest-latency
	// proxy on or off for every managed select group at once.
	CommandSetAutoFastest CommandKind = "set_auto_fastest"
	// CommandStreamProbe runs a steady-stream download round now.
	CommandStreamProbe CommandKind = "stream_probe"

	// CommandShow asks the window to come to the front.
	CommandShow CommandKind = "show"
	// CommandSetService replaces one service check's settings.
	CommandSetService CommandKind = "set_service"
	// CommandCheckService checks one service on its selected node now.
	CommandCheckService CommandKind = "check_service"
)

// Command is a deliberately narrow user-intent schema. Sensitive URLs may
// occur only in authenticated local edit requests, never events or responses.
type Command struct {
	Kind           CommandKind        `json:"kind"`
	GroupID        string             `json:"group_id,omitempty"`
	ChoiceID       string             `json:"choice_id,omitempty"`
	SubscriptionID string             `json:"subscription_id,omitempty"`
	ResourceID     string             `json:"resource_id,omitempty"`
	FilterID       string             `json:"filter_id,omitempty"`
	Config         *ConfigPatch       `json:"config,omitempty"`
	Automation     *AutomationSetting `json:"automation,omitempty"`
	Subscription   *SubscriptionEdit  `json:"subscription,omitempty"`
	Resource       *ResourceEdit      `json:"resource,omitempty"`
	Filter         *FilterEdit        `json:"filter,omitempty"`
	DNSRouting     *DNSRoutingEdit    `json:"dns_routing,omitempty"`
	ServiceID      string             `json:"service_id,omitempty"`
	Service        *ServiceEdit       `json:"service,omitempty"`
	// JobID is assigned by the server when it accepts the command; a client
	// cannot set it.
	JobID string `json:"-"`
}

// ConfigPatch contains only non-sensitive, typed settings that clients may
// change. Pointer fields distinguish an omitted setting from its zero value.
type ConfigPatch struct {
	SystemProxyEnabled           *bool   `json:"system_proxy_enabled,omitempty"`
	DNSListen                    *string `json:"dns_listen,omitempty"`
	MonitorEnabled               *bool   `json:"monitor_enabled,omitempty"`
	MonitorTestURL               *string `json:"monitor_test_url,omitempty"`
	MonitorSwitchPolicy          *string `json:"monitor_switch_policy,omitempty"`
	MonitorStreamURL             *string `json:"monitor_stream_url,omitempty"`
	MonitorStreamIntervalSeconds *uint32 `json:"monitor_stream_interval_seconds,omitempty"`
	MonitorIntervalSeconds       *uint32 `json:"monitor_interval_seconds,omitempty"`
	MonitorTimeoutMillis         *uint32 `json:"monitor_timeout_millis,omitempty"`
	MonitorConcurrency           *uint32 `json:"monitor_concurrency,omitempty"`
	MonitorThresholdMillis       *uint32 `json:"monitor_threshold_millis,omitempty"`
	AlertThresholdMillis         *uint32 `json:"alert_threshold_millis,omitempty"`
	MonitorConsecutiveBadSamples *uint32 `json:"monitor_consecutive_bad_samples,omitempty"`
	MonitorWindowSize            *uint32 `json:"monitor_window_size,omitempty"`
	MonitorMinCandidateSamples   *uint32 `json:"monitor_min_candidate_samples,omitempty"`
	MonitorMaxFailures           *uint32 `json:"monitor_max_failures,omitempty"`
	MonitorMinImprovementMillis  *uint32 `json:"monitor_min_improvement_millis,omitempty"`
	MonitorCooldownSeconds       *uint32 `json:"monitor_cooldown_seconds,omitempty"`
	MonitorJitterMillis          *uint32 `json:"monitor_jitter_millis,omitempty"`
	Binary                       *string `json:"binary,omitempty"`
	URLTestIntervalSeconds       *uint32 `json:"url_test_interval_seconds,omitempty"`
	URLTestToleranceMillis       *uint32 `json:"url_test_tolerance_millis,omitempty"`
	MixedPort                    *uint32 `json:"mixed_port,omitempty"`
	ProxyMode                    *string `json:"proxy_mode,omitempty"`
	TunEnabled                   *bool   `json:"tun_enabled,omitempty"`
	TunStack                     *string `json:"tun_stack,omitempty"`
	TunDNSMode                   *string `json:"tun_dns_mode,omitempty"`
}

// Empty reports whether the patch changes nothing.
func (p ConfigPatch) Empty() bool { return p == ConfigPatch{} }

// SubscriptionEdit changes only supplied fields. URL is required for a new
// source but omitted for edits that should retain its private stored value.
type SubscriptionEdit struct {
	Name                   *string `json:"name,omitempty"`
	URL                    *string `json:"url,omitempty"`
	UserAgent              *string `json:"user_agent,omitempty"`
	Enabled                *bool   `json:"enabled,omitempty"`
	RefreshIntervalSeconds *uint32 `json:"refresh_interval_seconds,omitempty"`
	TimeoutSeconds         *uint32 `json:"timeout_seconds,omitempty"`
	Route                  *string `json:"route,omitempty"`
	AllowHTTP              *bool   `json:"allow_http,omitempty"`
	AllowInvalidTLS        *bool   `json:"allow_invalid_tls,omitempty"`
}

type ResourceEdit struct {
	Kind            *string `json:"kind,omitempty"`
	Format          *string `json:"format,omitempty"`
	RuleType        *string `json:"rule_type,omitempty"`
	URL             *string `json:"url,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
	IntervalSeconds *uint32 `json:"interval_seconds,omitempty"`
	SHA256          *string `json:"sha256,omitempty"`
}

type FilterEdit struct {
	ResourceID *string `json:"resource_id,omitempty"`
	Format     *string `json:"format,omitempty"`
	Target     *string `json:"target,omitempty"`
	Enabled    *bool   `json:"enabled,omitempty"`
}

type DNSResolverSet struct {
	ID        string   `json:"id"`
	Endpoints []string `json:"endpoints"`
	DNSCrypt  bool     `json:"dnscrypt"`
}

type DNSRoute struct {
	Suffix      string `json:"suffix,omitempty"`
	GeoSite     string `json:"geosite,omitempty"`
	Resource    string `json:"resource,omitempty"`
	ResolverSet string `json:"resolver_set"`
}

type DNSRoutingEdit struct {
	ResolverSets []DNSResolverSet `json:"resolver_sets"`
	Routes       []DNSRoute       `json:"routes"`
}

// AutomationSetting changes the conservative per-group automation toggle.
type AutomationSetting struct {
	Enabled bool `json:"enabled"`
}

// Acknowledgement means the application accepted the intent into its queue;
// it does not mean that the requested work has completed.
type Acknowledgement struct {
	Queued bool `json:"queued"`
	// JobID names the queued work in Snapshot.Jobs and Snapshot.FinishedJobs.
	JobID string `json:"job_id,omitempty"`
}

// Event carries the sanitized core snapshot only. core.Snapshot intentionally
// contains no configuration or transport details.
type Event struct {
	Snapshot core.Snapshot `json:"snapshot"`
}

func validBinaryIntent(value string) bool {
	if value == "system" || value == "bundled" {
		return true
	}
	return value != "" && len(value) <= 4096 && filepath.IsAbs(value) && !strings.ContainsAny(value, "\x00\r\n")
}

func validTunStack(value string) bool {
	return slices.Contains(core.TunStacks, value)
}

func validTunDNSMode(value string) bool {
	return slices.Contains(core.TunDNSModes, value)
}

// ServiceEdit is the complete settings of one built-in service check.
type ServiceEdit struct {
	ID              string   `json:"id"`
	Enabled         bool     `json:"enabled"`
	Automatic       bool     `json:"automatic"`
	Regions         []string `json:"regions,omitempty"`
	IntervalSeconds uint32   `json:"interval_seconds"`
	Failures        int      `json:"failures"`
	DomainsResource string   `json:"domains_resource,omitempty"`
}

// NewServiceEdit copies a published service's settings into an edit.
func NewServiceEdit(item core.ServiceSnapshot) *ServiceEdit {
	return &ServiceEdit{ID: item.ID, Enabled: item.Enabled, Automatic: item.Automatic, Regions: slices.Clone(item.Regions),
		IntervalSeconds: item.IntervalSeconds, Failures: item.Failures, DomainsResource: item.DomainsResource}
}

// ParseRegions upper-cases comma- or space-separated region codes and drops
// duplicates; Command validation rejects malformed codes.
func ParseRegions(text string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' }) {
		if code := strings.ToUpper(field); !slices.Contains(out, code) {
			out = append(out, code)
		}
	}
	return out
}

func (c Command) validate() error {
	if c.Kind != CommandPutSubscription && c.Subscription != nil {
		return errors.New("unexpected subscription edit fields")
	}
	if c.Kind != CommandPutResource && c.Resource != nil || c.Kind != CommandPutFilter && c.Filter != nil {
		return errors.New("unexpected resource or filter edit fields")
	}
	if c.Kind != CommandSetDNSRouting && c.DNSRouting != nil {
		return errors.New("unexpected DNS routing fields")
	}
	if c.Kind != CommandSetService && c.Service != nil || c.Kind != CommandCheckService && c.ServiceID != "" {
		return errors.New("unexpected service fields")
	}
	validID := func(id string) bool { return stableIDPattern.MatchString(id) }
	hasOtherTarget := func(want string) bool {
		return (want != "subscription" && c.SubscriptionID != "") ||
			(want != "resource" && c.ResourceID != "") ||
			(want != "filter" && c.FilterID != "")
	}
	switch c.Kind {
	case CommandStart, CommandStop, CommandRestart, CommandReloadConfiguration, CommandTestNotification, CommandAuthorizeTun, CommandStreamProbe, CommandShow:
		if c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("unexpected command fields")
		}
	case CommandUpdateConfiguration:
		if c.GroupID != "" || c.ChoiceID != "" || c.Automation != nil || c.Config == nil || hasOtherTarget("") {
			return errors.New("invalid configuration command")
		}
		p := c.Config
		if p.Empty() {
			return errors.New("empty configuration patch")
		}
		if p.MonitorTestURL != nil && (len(*p.MonitorTestURL) > 2048 || strings.ContainsAny(*p.MonitorTestURL, "\x00\r\n")) {
			return errors.New("invalid monitor test URL")
		}
		if p.MonitorSwitchPolicy != nil && !monitor.ValidPolicyName(*p.MonitorSwitchPolicy) {
			return errors.New("invalid monitor switch policy")
		}
		if p.MonitorStreamURL != nil && monitor.ValidStreamURL(*p.MonitorStreamURL) != nil {
			return errors.New("invalid monitor stream URL")
		}
		if p.MonitorStreamIntervalSeconds != nil && (time.Duration(*p.MonitorStreamIntervalSeconds)*time.Second < monitor.MinStreamInterval || *p.MonitorStreamIntervalSeconds > 86400) {
			return errors.New("monitor stream interval out of range")
		}
		if p.TunStack != nil && !validTunStack(*p.TunStack) || p.TunDNSMode != nil && !validTunDNSMode(*p.TunDNSMode) {
			return errors.New("invalid TUN mode setting")
		}
		if p.ProxyMode != nil && !slices.Contains(core.ProxyModes, *p.ProxyMode) {
			return errors.New("invalid proxy mode")
		}
		if p.MixedPort != nil && (*p.MixedPort < core.MixedPortMin || *p.MixedPort > core.MixedPortMax) {
			return errors.New("mixed port out of range")
		}
		if p.DNSListen != nil && (len(*p.DNSListen) > 128 || strings.ContainsAny(*p.DNSListen, "\x00\r\n")) {
			return errors.New("invalid DNS listener")
		}
		if p.MonitorConcurrency != nil && (*p.MonitorConcurrency < 1 || *p.MonitorConcurrency > 64) || p.MonitorConsecutiveBadSamples != nil && (*p.MonitorConsecutiveBadSamples < 1 || *p.MonitorConsecutiveBadSamples > core.MonitorWindowMax) {
			return errors.New("monitor worker or sample count out of range")
		}
		if p.MonitorWindowSize != nil && (*p.MonitorWindowSize < core.MonitorWindowMin || *p.MonitorWindowSize > core.MonitorWindowMax) || p.MonitorMinCandidateSamples != nil && (*p.MonitorMinCandidateSamples < core.MonitorWindowMin || *p.MonitorMinCandidateSamples > core.MonitorWindowMax) || p.MonitorMaxFailures != nil && (*p.MonitorMaxFailures < 1 || *p.MonitorMaxFailures > core.MonitorWindowMax) {
			return errors.New("monitor stability window out of range")
		}
		if p.MonitorTimeoutMillis != nil && (*p.MonitorTimeoutMillis < 1 || *p.MonitorTimeoutMillis > 86400000) || p.MonitorThresholdMillis != nil && *p.MonitorThresholdMillis == 0 || p.MonitorMinImprovementMillis != nil && *p.MonitorMinImprovementMillis == 0 {
			return errors.New("monitor delay policy out of range")
		}
		if c.Config.MonitorIntervalSeconds != nil && (*c.Config.MonitorIntervalSeconds < 1 || *c.Config.MonitorIntervalSeconds > 86400) {
			return errors.New("monitor interval out of range")
		}
		if c.Config.AlertThresholdMillis != nil && (*c.Config.AlertThresholdMillis < 1 || *c.Config.AlertThresholdMillis > 60000) {
			return errors.New("alert threshold out of range")
		}
		if c.Config.Binary != nil && !validBinaryIntent(*c.Config.Binary) {
			return errors.New("invalid binary selection")
		}
	case CommandManualProbe, CommandFocusGroup:
		if !validID(c.GroupID) || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("invalid probe command")
		}
	case CommandSelectGroup:
		if !validID(c.GroupID) || !validID(c.ChoiceID) || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("invalid group selection command")
		}
	case CommandSetAutomation:
		if !validID(c.GroupID) || c.ChoiceID != "" || c.Config != nil || c.Automation == nil || hasOtherTarget("") {
			return errors.New("invalid automation command")
		}
	case CommandSetAutoFastest:
		if c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation == nil || hasOtherTarget("") {
			return errors.New("invalid auto fastest command")
		}
	case CommandPutSubscription:
		if !validID(c.SubscriptionID) || c.Subscription == nil || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("subscription") {
			return errors.New("invalid subscription edit command")
		}
		p := c.Subscription
		if p.Name == nil && p.URL == nil && p.UserAgent == nil && p.Enabled == nil && p.RefreshIntervalSeconds == nil && p.TimeoutSeconds == nil && p.Route == nil && p.AllowHTTP == nil && p.AllowInvalidTLS == nil {
			return errors.New("empty subscription edit")
		}
		if p.Name != nil && (len(*p.Name) > 128 || strings.ContainsAny(*p.Name, "\x00\r\n")) || p.URL != nil && (len(*p.URL) > 4096 || strings.ContainsAny(*p.URL, "\x00\r\n")) {
			return errors.New("invalid subscription edit field")
		}
		if p.UserAgent != nil {
			if len(*p.UserAgent) > 256 {
				return errors.New("invalid subscription user agent")
			}
			for _, r := range *p.UserAgent {
				if r < 0x20 || r > 0x7e {
					return errors.New("invalid subscription user agent")
				}
			}
		}
		if p.RefreshIntervalSeconds != nil && (*p.RefreshIntervalSeconds < 60 || *p.RefreshIntervalSeconds > 86400*30) || p.TimeoutSeconds != nil && (*p.TimeoutSeconds < 1 || *p.TimeoutSeconds > 300) {
			return errors.New("subscription schedule out of range")
		}
		if p.Route != nil && !download.ValidRoute(*p.Route) {
			return errors.New("invalid subscription route")
		}
	case CommandRefreshSubscription, CommandActivateSubscription, CommandDeleteSubscription:
		if !validID(c.SubscriptionID) || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("subscription") {
			return errors.New("invalid subscription command")
		}
	case CommandPutResource:
		if !validID(c.ResourceID) || c.Resource == nil || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("resource") {
			return errors.New("invalid resource edit command")
		}
		p := c.Resource
		if p.Kind == nil && p.Format == nil && p.RuleType == nil && p.URL == nil && p.Enabled == nil && p.IntervalSeconds == nil && p.SHA256 == nil {
			return errors.New("empty resource edit")
		}
		if p.URL != nil && (len(*p.URL) > 4096 || strings.ContainsAny(*p.URL, "\x00\r\n")) || p.IntervalSeconds != nil && (*p.IntervalSeconds < 60 || *p.IntervalSeconds > 86400*30) {
			return errors.New("invalid resource edit field")
		}
	case CommandPutFilter:
		if !validID(c.FilterID) || c.Filter == nil || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("filter") {
			return errors.New("invalid filter edit command")
		}
		p := c.Filter
		if p.ResourceID == nil && p.Format == nil && p.Target == nil && p.Enabled == nil {
			return errors.New("empty filter edit")
		}
		if p.ResourceID != nil && !validID(*p.ResourceID) || p.Target != nil && (len(*p.Target) > 128 || strings.ContainsAny(*p.Target, "\x00\r\n")) {
			return errors.New("invalid filter edit field")
		}
	case CommandSetDNSRouting:
		if c.DNSRouting == nil || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("invalid DNS routing command")
		}
		if len(c.DNSRouting.ResolverSets) > 256 || len(c.DNSRouting.Routes) > 1024 {
			return errors.New("DNS routing exceeds limits")
		}
		for _, set := range c.DNSRouting.ResolverSets {
			if !validID(set.ID) || len(set.Endpoints) == 0 || len(set.Endpoints) > 16 {
				return errors.New("invalid DNS resolver set")
			}
			for _, endpoint := range set.Endpoints {
				if len(endpoint) == 0 || len(endpoint) > 256 || strings.ContainsAny(endpoint, "\x00\r\n") {
					return errors.New("invalid DNS resolver endpoint")
				}
			}
		}
	case CommandRefreshResource:
		if !validID(c.ResourceID) || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("resource") {
			return errors.New("invalid resource command")
		}
	case CommandRefreshFilter:
		if !validID(c.FilterID) || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("filter") {
			return errors.New("invalid filter command")
		}
	case CommandSetService:
		edit := c.Service
		if edit == nil || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("invalid service command")
		}
		if _, ok := services.Lookup(edit.ID); !ok {
			return errors.New("unknown service")
		}
		if edit.IntervalSeconds < uint32(services.MinInterval/time.Second) || edit.IntervalSeconds > uint32(services.MaxInterval/time.Second) ||
			edit.Failures < 1 || edit.Failures > services.MaxFailures || len(edit.Regions) > services.MaxRegions {
			return errors.New("invalid service settings")
		}
		for _, region := range edit.Regions {
			if !services.ValidRegion(region) {
				return errors.New("invalid service region")
			}
		}
		if edit.DomainsResource != "" && !validID(edit.DomainsResource) {
			return errors.New("invalid service resource")
		}
	case CommandCheckService:
		if _, ok := services.Lookup(c.ServiceID); !ok || c.GroupID != "" || c.ChoiceID != "" || c.Config != nil || c.Automation != nil || hasOtherTarget("") {
			return errors.New("invalid service check command")
		}
	default:
		return errors.New("unknown command kind")
	}
	return nil
}

func validateSnapshot(snapshot core.Snapshot) error {
	switch snapshot.ActiveSource {
	case "", "none", "local", "subscription":
	default:
		return errors.New("ipc: invalid active source")
	}
	if len(snapshot.ConfigOverrides) > len(core.ConfigOverrideKeys) {
		return errors.New("ipc: invalid config override report")
	}
	for _, item := range snapshot.ConfigOverrides {
		if !item.Valid() {
			return errors.New("ipc: invalid config override report")
		}
	}
	if err := validateTunSnapshot(snapshot.Tun); err != nil {
		return err
	}
	itemLimit := (MaxFrameSize - 1024) / 256
	items := 0
	addItems := func(count int) bool {
		if count < 0 || count > itemLimit-items {
			return false
		}
		items += count
		return true
	}
	if !addItems(len(snapshot.Groups)) || !addItems(len(snapshot.Proxies)) ||
		!addItems(len(snapshot.Subscriptions)) || !addItems(len(snapshot.Resources)) ||
		!addItems(len(snapshot.Filters)) || !addItems(len(snapshot.DNS.ResolverSets)) || !addItems(len(snapshot.DNS.Routes)) ||
		!addItems(len(snapshot.Binary.Capabilities)) || !addItems(len(snapshot.Jobs)) || !addItems(len(snapshot.Errors)) ||
		len(snapshot.FinishedJobs) > core.MaxFinishedJobs || !addItems(len(snapshot.FinishedJobs)) ||
		len(snapshot.Diagnostics) > core.MaxDiagnostics || !addItems(len(snapshot.Diagnostics)) || !addItems(len(snapshot.Services)) {
		return ErrSnapshotTooLarge
	}
	textBytes := 0
	addText := func(values ...string) bool {
		for _, value := range values {
			if len(value) > MaxFrameSize/6-textBytes {
				return false
			}
			textBytes += len(value)
		}
		return true
	}
	for _, group := range snapshot.Groups {
		if !addItems(len(group.Proxies)) || !addText(group.ID, group.Label, group.Type, group.Selected) {
			return ErrSnapshotTooLarge
		}
		for _, proxy := range group.Proxies {
			if !addText(proxy) {
				return ErrSnapshotTooLarge
			}
		}
	}
	for _, proxy := range snapshot.Proxies {
		if !addText(proxy.ID, proxy.Label, proxy.GroupID, proxy.Outcome) {
			return ErrSnapshotTooLarge
		}
		if proxy.Failures < 0 || proxy.Failures > proxy.Samples || proxy.Samples > core.MonitorWindowMax || proxy.MedianMillis < 0 || proxy.JitterMillis < 0 ||
			proxy.StreamCompleted < 0 || proxy.StreamCompleted > proxy.StreamSamples || proxy.StreamSamples > core.MonitorWindowMax || proxy.StreamKBps < 0 {
			return errors.New("ipc: invalid proxy stability")
		}
	}
	for _, item := range snapshot.Switches {
		if !addItems(len(item.StreamEvidence)) {
			return ErrSnapshotTooLarge
		}
		for _, evidence := range item.StreamEvidence {
			if !addText(evidence.ProxyID, evidence.Outcome) {
				return ErrSnapshotTooLarge
			}
		}
	}
	for _, subscription := range snapshot.Subscriptions {
		if !addText(subscription.ID, subscription.Name, subscription.SourceHost, subscription.HashPrefix, subscription.LastFailure, subscription.Route) {
			return ErrSnapshotTooLarge
		}
		if subscription.Route != "" && !download.ValidRoute(subscription.Route) {
			return errors.New("ipc: invalid subscription policy")
		}
	}
	for _, resource := range snapshot.Resources {
		if !addText(resource.ID, resource.Kind, resource.SourceHost, resource.HashPrefix, resource.Destination, resource.LastResult) {
			return ErrSnapshotTooLarge
		}
	}
	for _, filter := range snapshot.Filters {
		if !addText(filter.ID, filter.ResourceID, filter.Format, filter.Target) {
			return ErrSnapshotTooLarge
		}
	}
	for _, set := range snapshot.DNS.ResolverSets {
		if !addItems(len(set.Endpoints)) || !addText(set.ID) {
			return ErrSnapshotTooLarge
		}
		for _, endpoint := range set.Endpoints {
			if !addText(endpoint) {
				return ErrSnapshotTooLarge
			}
		}
	}
	for _, route := range snapshot.DNS.Routes {
		if !addText(route.Suffix, route.GeoSite, route.Resource, route.ResolverSet) {
			return ErrSnapshotTooLarge
		}
	}
	if !addText(snapshot.Binary.Desired, snapshot.Binary.ObservedVersion, snapshot.Binary.LastCompatibilityFailure, snapshot.Monitor.TestURL, snapshot.DNS.Listen) {
		return ErrSnapshotTooLarge
	}
	for _, capability := range snapshot.Binary.Capabilities {
		if !addText(capability) {
			return ErrSnapshotTooLarge
		}
	}
	for _, jobs := range [][]core.JobSnapshot{snapshot.Jobs, snapshot.FinishedJobs} {
		for _, job := range jobs {
			if !addText(job.ID, job.Kind, job.State) {
				return ErrSnapshotTooLarge
			}
		}
	}
	for _, item := range snapshot.Errors {
		if !addText(item.File, item.Key, item.Kind, item.SourceID, item.Message) {
			return ErrSnapshotTooLarge
		}
	}
	for _, item := range snapshot.Diagnostics {
		if item.At < 0 || (item.Severity != "error" && item.Severity != "warning" && item.Severity != "info") || !stableIDPattern.MatchString(item.Kind) ||
			(item.SourceID != "" && !stableIDPattern.MatchString(item.SourceID)) || len(item.Message) == 0 || len(item.Message) > 160 ||
			strings.ContainsAny(item.Message, "\x00\r\n") || strings.Contains(item.Message, "://") {
			return errors.New("ipc: invalid diagnostic snapshot")
		}
		if !addText(item.Severity, item.Kind, item.SourceID, item.Message) {
			return ErrSnapshotTooLarge
		}
	}
	for _, service := range snapshot.Services {
		if _, ok := services.Lookup(service.ID); !ok || !slices.Contains([]string{"", "usable", "blocked", "error"}, service.Outcome) ||
			!slices.Contains([]string{"", "blocked", "failing", "exhausted"}, service.LastSwitch) ||
			service.Region != "" && !services.ValidRegion(service.Region) || len(service.Regions) > services.MaxRegions || strings.Contains(service.Selected, "://") {
			return errors.New("ipc: invalid service snapshot")
		}
		for _, region := range service.Regions {
			if !services.ValidRegion(region) {
				return errors.New("ipc: invalid service snapshot")
			}
		}
		if !addText(service.ID, service.Name, service.Selected, service.GroupID, service.DomainsResource, service.Region) {
			return ErrSnapshotTooLarge
		}
	}
	if textBytes > (MaxFrameSize-1024-items*256)/6 {
		return ErrSnapshotTooLarge
	}
	frame := serverFrame{Type: "response", RequestID: strings.Repeat("0", 64), Snapshot: &snapshot}
	body, err := json.Marshal(frame)
	if err != nil || len(body) > MaxFrameSize {
		return ErrSnapshotTooLarge
	}
	return nil
}

// validateTunSnapshot accepts the zero value so a snapshot taken before the
// first configuration load still crosses the boundary.
func validateTunSnapshot(tun core.TunSnapshot) error {
	switch tun.Privilege {
	case "", core.TunPrivilegeReady, core.TunPrivilegeMissing, core.TunPrivilegeStale, core.TunPrivilegeNoSUID, core.TunPrivilegeNoAgent, core.TunPrivilegeUnsupported:
	default:
		return errors.New("ipc: invalid TUN snapshot")
	}
	if tun.Stack != "" && !validTunStack(tun.Stack) || tun.DNSMode != "" && !validTunDNSMode(tun.DNSMode) ||
		tun.PrivilegedPath != "" && (len(tun.PrivilegedPath) > 4096 || !filepath.IsAbs(tun.PrivilegedPath) || strings.ContainsAny(tun.PrivilegedPath, "\x00\r\n")) ||
		len(tun.Device) > 15 || strings.ContainsAny(tun.Device, "\x00\r\n/ ") ||
		len(tun.LastFailure) > 160 || strings.ContainsAny(tun.LastFailure, "\x00\r\n") || strings.Contains(tun.LastFailure, "://") {
		return errors.New("ipc: invalid TUN snapshot")
	}
	return nil
}

type clientFrame struct {
	Type      string   `json:"type"`
	Version   uint16   `json:"version,omitempty"`
	Subscribe bool     `json:"subscribe,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
	Operation string   `json:"operation,omitempty"`
	Command   *Command `json:"command,omitempty"`
}

type serverFrame struct {
	Type            string           `json:"type"`
	Version         uint16           `json:"version,omitempty"`
	RequestID       string           `json:"request_id,omitempty"`
	Acknowledgement *Acknowledgement `json:"acknowledgement,omitempty"`
	Snapshot        *core.Snapshot   `json:"snapshot,omitempty"`
	Error           *protocolError   `json:"error,omitempty"`
}

type protocolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
