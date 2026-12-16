package config

import (
	"time"

	"github.com/fishman/clashpulse/core"
)

type Snapshot struct {
	App           App
	Mihomo        Mihomo
	Monitor       Monitor
	DNS           DNS
	Tun           Tun
	Subscriptions []Subscription
	Resources     []Resource
	Filters       []Filter
	Services      []Service
}

type App struct {
	SystemProxy SystemProxy
}

type SystemProxy struct {
	Enabled bool
}

// Tun is user intent for Mihomo's TUN inbound; [tun] in config.toml. Stack and
// DNSMode take the core.TunStacks and core.TunDNSModes values.
type Tun struct {
	Enabled bool
	Stack   string
	DNSMode string
}

type Mihomo struct {
	Binary string
	// Zero leaves each group's own delay setting in the source profile untouched.
	URLTestInterval  time.Duration
	URLTestTolerance time.Duration
	// MixedPort is the loopback port Mihomo serves HTTP, HTTPS, and SOCKS on.
	MixedPort int
	// Mode is Mihomo's routing mode, one of core.ProxyModes.
	Mode string
	// DebugLog keeps Mihomo stdout and stderr in the private state directory.
	// It records destination hostnames, so it stays opt-in.
	DebugLog bool
}

// DefaultMixedPort is the fixed loopback port used when config.toml sets none.
const DefaultMixedPort = 7899

type Monitor struct {
	Enabled               bool
	TestURL               string
	SwitchPolicy          string
	StreamURL             string
	StreamInterval        time.Duration
	Interval              time.Duration
	Timeout               time.Duration
	Concurrency           int
	Threshold             time.Duration
	AlertThreshold        time.Duration
	ConsecutiveBadSamples int
	WindowSize            int
	MinCandidateSamples   int
	MaxFailures           int
	MinImprovement        time.Duration
	Cooldown              time.Duration
	Jitter                time.Duration
	AutomatedGroups       []string
}

type DNS struct {
	Listen       string
	ResolverSets []ResolverSet
	Routes       []DNSRoute
}

type Subscription struct {
	ID              string
	Name            string
	URL             string
	UserAgent       string
	Enabled         bool
	RefreshInterval time.Duration
	Timeout         time.Duration
	Route           string
	AllowHTTP       bool
	AllowInvalidTLS bool
}

type ResourceKind string

const (
	ResourceGeoIP        ResourceKind = core.GeoIPFile
	ResourceGeoSite      ResourceKind = core.GeoSiteFile
	ResourceMMDB         ResourceKind = core.MMDBFile
	ResourceRuleSet      ResourceKind = "rule-set"
	ResourceRuleProvider ResourceKind = "rule-provider"
)

type ResourceFormat string

const (
	FormatDAT  ResourceFormat = "dat"
	FormatMMDB ResourceFormat = "mmdb"
	FormatYAML ResourceFormat = "yaml"
	FormatText ResourceFormat = "text"
	FormatMRS  ResourceFormat = "mrs"
)

type RuleType string

const (
	RuleDomain    RuleType = "domain"
	RuleIPCIDR    RuleType = "ipcidr"
	RuleClassical RuleType = "classical"
)

// Service is user intent for one built-in service check; [[service]] in
// config.toml. Regions are ISO 3166-1 alpha-2 codes.
type Service struct {
	ID              string
	Enabled         bool
	Regions         []string
	CheckInterval   time.Duration
	Failures        int
	Automatic       bool
	DomainsResource string
}

const (
	DefaultServiceInterval = 30 * time.Minute
	DefaultServiceFailures = 2
)

type Resource struct {
	ID       string
	Kind     ResourceKind
	Format   ResourceFormat
	RuleType RuleType
	URL      string
	Enabled  bool
	Interval time.Duration
	SHA256   string
}

type ResolverSet struct {
	ID        string
	Endpoints []string
	DNSCrypt  bool
}

type DNSRoute struct {
	Suffix      string
	GeoSite     string
	Resource    string
	ResolverSet string
}

type Filter struct {
	ID       string
	Resource string
	Format   ResourceFormat
	Target   string
	Enabled  bool
}

type Change struct {
	Section  string
	Sections []string
	Before   Snapshot
	After    Snapshot
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := s
	out.Subscriptions = cloneSubscriptions(s.Subscriptions)
	out.Resources = cloneResources(s.Resources)
	out.Filters = cloneFilters(s.Filters)
	out.Monitor.AutomatedGroups = cloneStrings(s.Monitor.AutomatedGroups)
	out.DNS.ResolverSets = cloneResolverSets(s.DNS.ResolverSets)
	out.DNS.Routes = cloneDNSRoutes(s.DNS.Routes)
	out.Services = cloneServices(s.Services)
	return out
}

func cloneSubscriptions(in []Subscription) []Subscription {
	if len(in) == 0 {
		return nil
	}
	out := make([]Subscription, len(in))
	copy(out, in)
	return out
}

func cloneResources(in []Resource) []Resource {
	if len(in) == 0 {
		return nil
	}
	out := make([]Resource, len(in))
	copy(out, in)
	return out
}

func cloneFilters(in []Filter) []Filter {
	if len(in) == 0 {
		return nil
	}
	out := make([]Filter, len(in))
	copy(out, in)
	return out
}

func cloneResolverSets(in []ResolverSet) []ResolverSet {
	if len(in) == 0 {
		return nil
	}
	out := make([]ResolverSet, len(in))
	for i := range in {
		out[i] = in[i]
		out[i].Endpoints = cloneStrings(in[i].Endpoints)
	}
	return out
}

func cloneDNSRoutes(in []DNSRoute) []DNSRoute {
	if len(in) == 0 {
		return nil
	}
	out := make([]DNSRoute, len(in))
	copy(out, in)
	return out
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneServices(in []Service) []Service {
	if len(in) == 0 {
		return nil
	}
	out := make([]Service, len(in))
	for i, service := range in {
		out[i] = service
		out[i].Regions = cloneStrings(service.Regions)
	}
	return out
}
