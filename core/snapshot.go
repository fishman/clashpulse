package core

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/fishman/clashpulse/localize"
)

const MaxDiagnostics = 200

// MihomoCapabilities names every capability a compatibility failure may cite.
// Managed data files, which Mihomo capabilities and resource kinds name alike.
const (
	GeoIPFile   = "geoip.dat"
	GeoSiteFile = "geosite.dat"
	MMDBFile    = "Country.mmdb"
)

var MihomoCapabilities = []string{GeoIPFile, GeoSiteFile, MMDBFile, "pinned-listener"}

// MaxFinishedJobs bounds the recent job outcomes a snapshot retains, so a
// client that missed a coalesced event can still read its result.
const MaxFinishedJobs = 32

type GroupSnapshot struct {
	ID                string
	Label             string
	Type              string
	Selected          string
	Proxies           []string
	AutomationEnabled bool
	ManualOverride    bool
	// NotRunning marks a group read from the active profile while Mihomo is
	// off or has not reported yet: no selection, no measurements.
	NotRunning bool
	// IntervalSeconds is a url-test group's profile test interval; 0 when unknown.
	IntervalSeconds int
}

type ProxySnapshot struct {
	ID            string
	Label         string
	GroupID       string
	LatencyMillis int64
	FinishedAt    int64
	Outcome       string
	// MihomoMillis is what mihomo's own url-test last reported for this node,
	// shown where this application never probed the group itself.
	MihomoMillis int64
	// Window statistics over this group's probe history; Samples == 0 means
	// no window yet. Median and jitter cover successful probes only.
	MedianMillis int64
	JitterMillis int64
	Samples      int
	Failures     int
	// Stream pull window under steady_stream; StreamKBps is the median
	// throughput of completed pulls.
	StreamSamples   int
	StreamCompleted int
	StreamKBps      int64
}

// StabilityLabel summarizes the probe window, or "" before any window exists.
// Median and jitter are omitted when every sample failed.
func (p ProxySnapshot) StabilityLabel() string {
	if p.Samples <= 0 {
		return ""
	}
	failed := fmt.Sprintf(localize.T("%d/%d failed"), p.Failures, p.Samples)
	if p.Failures >= p.Samples {
		return failed
	}
	return fmt.Sprintf(localize.T("median %d ms \u00b1%d ms"), p.MedianMillis, p.JitterMillis) + " \u00b7 " + failed
}

// StreamLabel summarizes the stream pull window, or "" before any pull.
func (p ProxySnapshot) StreamLabel() string {
	if p.StreamSamples <= 0 {
		return ""
	}
	label := fmt.Sprintf(localize.T("%d/%d downloads"), p.StreamCompleted, p.StreamSamples)
	if p.StreamKBps > 0 {
		label += " \u00b7 " + fmt.Sprintf(localize.T("%d KB/s"), p.StreamKBps)
	}
	return label
}

type UsageSnapshot struct {
	UploadedBytes   uint64
	DownloadedBytes uint64
	TotalBytes      uint64
	ExpiresAt       int64
}

type SubscriptionSnapshot struct {
	ID, Name, SourceHost, HashPrefix, AppliedHashPrefix string
	Route                                               string
	RefreshIntervalSeconds, TimeoutSeconds              uint32
	AllowHTTP, AllowInvalidTLS                          bool
	Enabled, Active, PendingActivation                  bool
	LastCheck, LastSuccess, NextDue                     int64
	LastFailure                                         string
	Usage                                               *UsageSnapshot
}

type ResourceSnapshot struct {
	ID, Kind, Format, RuleType, SourceHost, HashPrefix, Destination string
	Validated, Enabled                                              bool
	LastResult                                                      string
	LastCheck, LastSuccess, NextDue                                 int64
}

type FilterSnapshot struct {
	ID, ResourceID, Format, Target, SourceHost, HashPrefix, Destination, LastFailure string
	Enabled, Validated                                                               bool
	LastSuccess, NextDue                                                             int64
}

type BinarySnapshot struct {
	Desired, ObservedVersion, LastCompatibilityFailure string
	Capabilities                                       []string
}

type ConfigOverrideSnapshot struct {
	Key, Change string
}

// ConfigOverrideKeys are the profile keys the generated configuration may
// override, in report order.
var ConfigOverrideKeys = []string{
	"mixed-port", "port", "socks-port", "external-controller", "secret", "allow-lan", "bind-address",
	"dns.listen", "external-controller-unix", "external-controller-tls", "external-controller-cors", "external-ui", "dns.nameserver-policy",
	"rule-providers", "proxy-groups", "rules",
	"tun", "dns.enable", "dns.enhanced-mode", "dns.fake-ip-range", "dns.fake-ip-range6", "dns.fake-ip-filter",
	"mode", "listeners",
}

func (o ConfigOverrideSnapshot) Valid() bool {
	if o.Change != "added" && o.Change != "replaced" && o.Change != "removed" {
		return false
	}
	return slices.Contains(ConfigOverrideKeys, o.Key)
}

func (o ConfigOverrideSnapshot) Description() string {
	if !o.Valid() {
		return ""
	}
	return localize.T("override." + o.Key)
}

type MonitorSnapshot struct {
	Enabled      bool
	TestURL      string
	SwitchPolicy string
	// The stream URL itself stays out of snapshots like a private source.
	StreamURLConfigured    bool
	StreamIntervalSeconds  int64
	URLTestIntervalSeconds int64
	URLTestToleranceMillis int64
	IntervalSeconds        int64
	TimeoutMillis          int64
	Concurrency            int
	ThresholdMillis        int64
	AlertThresholdMillis   int64
	ConsecutiveBadSamples  int
	WindowSize             int
	MinCandidateSamples    int
	MaxFailures            int
	MinImprovementMillis   int64
	CooldownSeconds        int64
	JitterMillis           int64
	// AutoFastest is true when the monitor runs lowest_latency switching for
	// every managed select group.
	AutoFastest bool
}

type ResolverSetSnapshot struct {
	ID        string
	Endpoints []string
	DNSCrypt  bool
}

type DNSRouteSnapshot struct {
	Suffix, GeoSite, Resource, ResolverSet string
}

type DNSSnapshot struct {
	Listen       string
	ResolverSets []ResolverSetSnapshot
	Routes       []DNSRouteSnapshot
}

type SystemProxySnapshot struct {
	Enabled bool
	Active  bool
}

// TunSnapshot reports TUN intent and runtime state. Privilege is one of the
// TunPrivilege* values; PrivilegedPath is not secret and lets clients show
// the manual setcap command.
type TunSnapshot struct {
	Enabled        bool
	Active         bool
	Stack          string
	DNSMode        string
	Privilege      string
	PrivilegedPath string
	Device         string
	LastFailure    string
	Leftover       bool
}

const (
	TunPrivilegeReady       = "ready"
	TunPrivilegeMissing     = "missing"
	TunPrivilegeStale       = "stale"
	TunPrivilegeNoSUID      = "nosuid"
	TunPrivilegeNoAgent     = "no-agent"
	TunPrivilegeUnsupported = "unsupported-platform"

	// MixedPortMin and MixedPortMax bound the configured mixed port; Mihomo runs
	// unprivileged and cannot bind below 1024.
	MixedPortMin = 1024
	MixedPortMax = 65535

	ProxyModeRule   = "rule"
	ProxyModeGlobal = "global"
	ProxyModeDirect = "direct"

	TunStackGVisor = "gvisor"
	TunStackMixed  = "mixed"
	TunStackSystem = "system"

	TunDNSProfile   = "profile"
	TunDNSFakeIP    = "fake-ip"
	TunDNSRedirHost = "redir-host"
)

// TunStacks and TunDNSModes are every valid [tun] stack and dns_mode.
var (
	// ProxyModes are Mihomo's routing modes; rule is the default.
	ProxyModes  = []string{ProxyModeRule, ProxyModeGlobal, ProxyModeDirect}
	TunStacks   = []string{TunStackGVisor, TunStackMixed, TunStackSystem}
	TunDNSModes = []string{TunDNSProfile, TunDNSFakeIP, TunDNSRedirHost}
)

// MonitorWindowMin and MonitorWindowMax bound the per-node probe window. The
// window's candidate-success count shares the window's lower bound; its
// failure and consecutive-bad-sample counts start at 1.
const (
	MonitorWindowMin = 2
	MonitorWindowMax = 20
)

// ManualGrantCommand is the command a user runs to grant TUN privilege when
// no polkit agent can, or "" when it cannot help: file capabilities are
// ignored on a nosuid mount whoever sets them.
func (t TunSnapshot) ManualGrantCommand() string {
	if t.Privilege != TunPrivilegeNoAgent || t.PrivilegedPath == "" {
		return ""
	}
	return "sudo setcap cap_net_admin+ep " + t.PrivilegedPath
}

type ProbeSnapshot struct {
	ProxyID       string
	FinishedAt    int64
	LatencyMillis int64
	Outcome       string
}

type StreamProbeSnapshot struct {
	ProxyID    string
	FinishedAt int64
	Outcome    string
	KBps       int64
}

// Label is the localized outcome of one stream pull, with the throughput of
// a completed pull.
func (s StreamProbeSnapshot) Label() string {
	label := localize.Code("stream.outcome", s.Outcome)
	if s.Outcome == "success" {
		label += " \u00b7 " + fmt.Sprintf(localize.T("%d KB/s"), s.KBps)
	}
	return label
}

type SwitchSnapshot struct {
	GroupID, OldID, NewID, Reason string
	At                            int64
	Evidence                      []ProbeSnapshot
	StreamEvidence                []StreamProbeSnapshot
}

type JobSnapshot struct {
	ID, Kind, State string
}
type ErrorSnapshot struct {
	File, Key, Kind, SourceID, Message string
}

type DiagnosticSnapshot struct {
	At                                int64
	Severity, Kind, SourceID, Message string
}

// DiagnosticSource names a diagnostic's source for display. A stream probe
// carries an opaque node ID, shown through ProxyLabel.
func DiagnosticSource(proxies []ProxySnapshot, diagnostic DiagnosticSnapshot) string {
	if diagnostic.Kind != "stream_probe" {
		return diagnostic.SourceID
	}
	return ProxyLabel(proxies, diagnostic.SourceID)
}

// DiagnosticText renders a diagnostic as one localized sentence: the
// operation and its source, then what happened, e.g.
// "Refresh subscription main: failed: HTTP 429 Too Many Requests".
func DiagnosticText(proxies []ProxySnapshot, diagnostic DiagnosticSnapshot) string {
	return DiagnosticSubject(proxies, diagnostic) + ": " + DiagnosticOutcome(diagnostic)
}

// DiagnosticSubject names the operation and its source, e.g.
// "Refresh subscription main".
func DiagnosticSubject(proxies []ProxySnapshot, diagnostic DiagnosticSnapshot) string {
	subject := localize.Code("operation", diagnostic.Kind)
	if source := DiagnosticSource(proxies, diagnostic); source != "" {
		subject += " " + source
	}
	return subject
}

// DiagnosticOutcome says what happened, e.g. "failed: HTTP 429 Too Many
// Requests"; a narrow client shows it alone when the subject does not fit.
func DiagnosticOutcome(diagnostic DiagnosticSnapshot) string {
	switch {
	case diagnostic.Severity == "error" && diagnostic.Message == "operation failed":
		return localize.T("failed")
	case diagnostic.Severity == "error":
		return fmt.Sprintf(localize.T("failed: %s"), diagnosticDetail(diagnostic.Message))
	case diagnostic.Message == "recovered":
		return localize.T("working again")
	}
	return localize.T(diagnostic.Message)
}

// diagnosticDetail names an HTTP status the service reported only by number.
func diagnosticDetail(message string) string {
	var code int
	if n, err := fmt.Sscanf(message, "HTTP %d", &code); n == 1 && err == nil {
		if text := http.StatusText(code); text != "" && message == fmt.Sprintf("HTTP %d", code) {
			return message + " " + text
		}
	}
	return localize.T(message)
}

// ProxyLabel names a node for display: its masked row label, or the
// 8-character ID prefix when no row carries it.
func ProxyLabel(proxies []ProxySnapshot, id string) string {
	for _, proxy := range proxies {
		if proxy.ID == id && proxy.Label != "" {
			return proxy.Label
		}
	}
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// ServiceSnapshot is one service check's settings and latest result on the
// service group's selected node. Selected is a masked label.
type ServiceSnapshot struct {
	ID, Name        string
	Enabled         bool
	Automatic       bool
	Regions         []string
	IntervalSeconds uint32
	Failures        int
	DomainsResource string
	GroupID         string
	Selected        string
	Outcome         string // "usable", "blocked", "error", ""
	Region          string
	LastCheck       int64
	NextCheck       int64
	LastSwitch      string // "", "blocked", "failing", "exhausted"
}

type Snapshot struct {
	Revision       uint64
	ActiveSource   string
	ServiceRunning bool
	// ShowRevision grows on each show request; a window raises itself on change.
	ShowRevision uint64
	// FocusedGroup is the remembered group the Proxies page opens on.
	FocusedGroup    string
	ConfigOverrides []ConfigOverrideSnapshot
	Groups          []GroupSnapshot
	Proxies         []ProxySnapshot
	Subscriptions   []SubscriptionSnapshot
	Resources       []ResourceSnapshot
	Filters         []FilterSnapshot
	Binary          BinarySnapshot
	Monitor         MonitorSnapshot
	DNS             DNSSnapshot
	SystemProxy     SystemProxySnapshot
	// MixedPort is the configured loopback port for HTTP, HTTPS, and SOCKS.
	MixedPort int
	// ProxyMode is the configured Mihomo routing mode.
	ProxyMode string
	Tun       TunSnapshot
	Jobs      []JobSnapshot
	// FinishedJobs holds recent outcomes, oldest first: succeeded, failed, or
	// cancelled.
	FinishedJobs []JobSnapshot
	Switches     []SwitchSnapshot
	Errors       []ErrorSnapshot
	Diagnostics  []DiagnosticSnapshot
	Services     []ServiceSnapshot
}

// AnyGroupRunning reports whether Mihomo reports at least one group, which a
// stream probe needs: groups read from the profile alone have no listener.
func (s Snapshot) AnyGroupRunning() bool {
	return slices.ContainsFunc(s.Groups, func(group GroupSnapshot) bool { return !group.NotRunning })
}

func NewSnapshot(groups []GroupSnapshot) Snapshot {
	return CloneSnapshot(Snapshot{Groups: groups})
}

func CloneSnapshot(snapshot Snapshot) Snapshot {
	out := snapshot
	out.Groups = append([]GroupSnapshot(nil), snapshot.Groups...)
	for i := range out.Groups {
		out.Groups[i].Proxies = append([]string(nil), snapshot.Groups[i].Proxies...)
	}
	out.Proxies = append([]ProxySnapshot(nil), snapshot.Proxies...)
	out.Subscriptions = append([]SubscriptionSnapshot(nil), snapshot.Subscriptions...)
	for i := range out.Subscriptions {
		if snapshot.Subscriptions[i].Usage != nil {
			usage := *snapshot.Subscriptions[i].Usage
			out.Subscriptions[i].Usage = &usage
		}
	}
	out.Resources = append([]ResourceSnapshot(nil), snapshot.Resources...)
	out.ConfigOverrides = append([]ConfigOverrideSnapshot(nil), snapshot.ConfigOverrides...)
	out.Filters = append([]FilterSnapshot(nil), snapshot.Filters...)
	out.DNS.ResolverSets = append([]ResolverSetSnapshot(nil), snapshot.DNS.ResolverSets...)
	for i := range out.DNS.ResolverSets {
		out.DNS.ResolverSets[i].Endpoints = append([]string(nil), snapshot.DNS.ResolverSets[i].Endpoints...)
	}
	out.DNS.Routes = append([]DNSRouteSnapshot(nil), snapshot.DNS.Routes...)
	out.Binary.Capabilities = append([]string(nil), snapshot.Binary.Capabilities...)
	out.Jobs = append([]JobSnapshot(nil), snapshot.Jobs...)
	out.FinishedJobs = append([]JobSnapshot(nil), snapshot.FinishedJobs...)
	out.Errors = append([]ErrorSnapshot(nil), snapshot.Errors...)
	out.Diagnostics = append([]DiagnosticSnapshot(nil), snapshot.Diagnostics...)
	out.Switches = append([]SwitchSnapshot(nil), snapshot.Switches...)
	for i := range out.Switches {
		out.Switches[i].Evidence = append([]ProbeSnapshot(nil), snapshot.Switches[i].Evidence...)
		out.Switches[i].StreamEvidence = append([]StreamProbeSnapshot(nil), snapshot.Switches[i].StreamEvidence...)
	}
	out.Services = append([]ServiceSnapshot(nil), snapshot.Services...)
	for i := range out.Services {
		out.Services[i].Regions = append([]string(nil), snapshot.Services[i].Regions...)
	}
	return out
}

// Group types as profiles spell them, the builtin targets, and the controller's
// spellings; this block is the one place that knows the strings.
const (
	GroupSelect   = "select"
	GroupURLTest  = "url-test"
	GroupFallback = "fallback"

	TargetDirect = "DIRECT"
	TargetReject = "REJECT"

	controllerSelector = "Selector"
	controllerURLTest  = "URLTest"
)

func IsSelectType(kind string) bool  { return kind == controllerSelector || kind == GroupSelect }
func IsURLTestType(kind string) bool { return kind == controllerURLTest || kind == GroupURLTest }

// Kinds of managed source, as commands, refreshes, and diagnostics name them.
const (
	KindSubscription = "subscription"
	KindResource     = "resource"
	KindFilter       = "filter"
)
