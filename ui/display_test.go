package ui

import (
	"slices"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/localize"
)

func TestSourceHostLabelRejectsURLsAndCredentials(t *testing.T) {
	for _, host := range []string{"", "https://user:secret@example.org/path", "user:secret@example.org", "example.org/path", "example.org?token=secret"} {
		if got := sourceHostLabel(host); got != "Unknown source" {
			t.Errorf("sourceHostLabel(%q) = %q, want safe fallback", host, got)
		}
	}
	if got := sourceHostLabel("provider.example:8443"); got != "provider.example:8443" {
		t.Fatalf("valid host label = %q", got)
	}
}

func TestStatusLabelsDoNotExposeFailureDetails(t *testing.T) {
	secret := "authorization bearer-secret"
	subscription := core.SubscriptionSnapshot{ID: "feed-1", Enabled: true, Active: true, LastFailure: secret}
	resource := core.ResourceSnapshot{ID: "resource-1", Enabled: true, Validated: true, LastResult: "failed: " + secret}
	for _, got := range []string{subscriptionStatus(subscription), resourceStatus(resource)} {
		if strings.Contains(got, secret) {
			t.Fatalf("status leaked failure details: %q", got)
		}
	}
	if got := subscriptionStatus(subscription); got != "Active (Needs attention)" {
		t.Errorf("active subscription failure status = %q", got)
	}
	subscription.Active = false
	if got := subscriptionStatus(subscription); got != "Needs attention" {
		t.Errorf("subscription failure status = %q", got)
	}
	if got := resourceStatus(resource); got != "Needs attention" {
		t.Errorf("resource failure status = %q", got)
	}
	resource.LastResult = "updated successfully"
	if got := resourceStatus(resource); got != "Needs attention" {
		t.Errorf("resource failure signal status = %q", got)
	}
	resource.LastResult = ""
	if got := resourceStatus(resource); got != "Ready" {
		t.Errorf("validated resource status = %q", got)
	}
}

func TestProxyRowShowsOnlySelectionAndLatency(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	page := newProxyPage(nil)
	page.update(core.Snapshot{
		Groups:  []core.GroupSnapshot{{ID: "g1", Type: "Selector", Selected: "p1", Proxies: []string{"p1"}}},
		Proxies: []core.ProxySnapshot{{GroupID: "g1", ID: "p1", Label: "node-a", LatencyMillis: 42, Outcome: "private detail"}},
	})
	row := page.list.CreateItem()
	page.list.UpdateItem(0, row)
	if got := proxyRowCells(row); got != (proxyRowText{"node-a", "", localize.T("Active"), "42 ms"}) || strings.Contains(strings.Join(rowLabels(row), " "), "private detail") {
		t.Fatalf("proxy row exposed outcome or lost separate cells: %+v", got)
	}
}

func TestProxyRowFallsBackToMihomoReportedLatency(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	page := newProxyPage(nil)
	page.update(core.Snapshot{
		Groups:  []core.GroupSnapshot{{ID: "g1", Type: "url-test", Selected: "p1", Proxies: []string{"p1"}}},
		Proxies: []core.ProxySnapshot{{GroupID: "g1", ID: "p1", Label: "node-a", MihomoMillis: 123}},
	})
	row := page.list.CreateItem()
	page.list.UpdateItem(0, row)
	if got, want := proxyRowCells(row), (proxyRowText{"node-a", "", localize.T("Active"), "123 ms (mihomo)"}); got != want {
		t.Fatalf("url-test row = %+v, want %+v", got, want)
	}
}

func TestProxyRowShowsStabilityOnlyAfterSamples(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	for _, tc := range []struct {
		proxy         core.ProxySnapshot
		detail, badge string
	}{
		{core.ProxySnapshot{LatencyMillis: 120, MedianMillis: 130, JitterMillis: 20, Samples: 5, Failures: 1}, "median 130 ms \u00b120 ms \u00b7 1/5 failed", "120 ms"},
		{core.ProxySnapshot{Samples: 3, Failures: 3}, "3/3 failed", "-"},
		{core.ProxySnapshot{LatencyMillis: 120, MedianMillis: 130, JitterMillis: 20}, "", "120 ms"},
		{core.ProxySnapshot{LatencyMillis: 120, MedianMillis: 130, JitterMillis: 20, Samples: 5, Failures: 1, StreamSamples: 5, StreamCompleted: 4, StreamKBps: 1800}, "median 130 ms \u00b120 ms \u00b7 1/5 failed \u00b7 4/5 downloads \u00b7 1800 KB/s", "120 ms"},
		{core.ProxySnapshot{LatencyMillis: 120, StreamSamples: 2}, "0/2 downloads", "120 ms"},
	} {
		tc.proxy.GroupID, tc.proxy.ID, tc.proxy.Label = "g1", "p1", "node-a"
		page := newProxyPage(nil)
		page.update(core.Snapshot{
			Groups:  []core.GroupSnapshot{{ID: "g1", Type: "Selector", Selected: "p1", Proxies: []string{"p1"}}},
			Proxies: []core.ProxySnapshot{tc.proxy},
		})
		row := page.list.CreateItem()
		page.list.UpdateItem(0, row)
		if got, want := proxyRowCells(row), (proxyRowText{"node-a", tc.detail, localize.T("Active"), tc.badge}); got != want {
			t.Fatalf("proxy row = %+v, want %+v", got, want)
		}
	}
}

func TestMonitorThresholdAndCompatibilityLabelsAreSafe(t *testing.T) {
	if got := monitorThresholdLabel(core.MonitorSnapshot{AlertThresholdMillis: 250}); got != "250 ms" {
		t.Fatalf("threshold label = %q", got)
	}
	if got := monitorThresholdLabel(core.MonitorSnapshot{}); got != "Not configured" {
		t.Fatalf("empty threshold label = %q", got)
	}
	failure := "secret path /home/user/private/config.toml"
	if got := compatibilityLabel(failure); got != "Compatibility issue reported" || strings.Contains(got, failure) {
		t.Fatalf("compatibility label exposed detail: %q", got)
	}
	if got := compatibilityLabel("resource geo requires geoip.dat"); got != "resource geo requires geoip.dat" {
		t.Fatalf("safe named capability was hidden: %q", got)
	}
	if got := compatibilityLabel("resource monitor.switch_policy requires pinned-listener"); got != "resource monitor.switch_policy requires pinned-listener" {
		t.Fatalf("pinned listener capability was hidden: %q", got)
	}
	if got := compatibilityLabel("bundled Mihomo failed verification"); got != "bundled Mihomo failed verification" {
		t.Fatalf("bundle verification failure was hidden: %q", got)
	}
}

func TestLastSwitchSummaryShowsDecisionEvidence(t *testing.T) {
	view := core.Snapshot{Switches: []core.SwitchSnapshot{{
		OldID: "aaaaaaaa11111111", NewID: "bbbbbbbb22222222", Reason: "materially better candidate",
		Evidence:       []core.ProbeSnapshot{{ProxyID: "aaaaaaaa11111111", Outcome: "timeout"}, {ProxyID: "bbbbbbbb22222222", Outcome: "success", LatencyMillis: 180}},
		StreamEvidence: []core.StreamProbeSnapshot{{ProxyID: "aaaaaaaa11111111", Outcome: "reset"}, {ProxyID: "bbbbbbbb22222222", Outcome: "success", KBps: 1800}},
	}}}
	got := overviewSwitchText(view)
	for _, piece := range []string{"aaaaaaaa -> bbbbbbbb", "materially better candidate", "timeout 0 ms", "success 180 ms", "aaaaaaaa download reset", "bbbbbbbb download completed \u00b7 1800 KB/s"} {
		if !strings.Contains(got, piece) {
			t.Fatalf("switch evidence missing %q: %q", piece, got)
		}
	}
	if strings.Contains(got, "download reset \u00b7") {
		t.Fatalf("interrupted pull shows a throughput: %q", got)
	}
	localize.SetLanguage("zh-CN")
	t.Cleanup(func() { localize.SetLanguage("en") })
	if got := overviewSwitchText(view); !strings.Contains(got, "\u4e0b\u8f7d\u88ab\u91cd\u7f6e") || strings.Contains(got, "download") {
		t.Fatalf("Chinese stream evidence = %q", got)
	}
}

func TestMainlandSwitchEvidenceUsesFixedDisplayTranslations(t *testing.T) {
	localize.SetLanguage("zh-CN")
	t.Cleanup(func() { localize.SetLanguage("en") })
	view := core.Snapshot{Switches: []core.SwitchSnapshot{{OldID: "aaaaaaaa11111111", NewID: "bbbbbbbb22222222", Reason: "materially better candidate", Evidence: []core.ProbeSnapshot{{ProxyID: "aaaaaaaa11111111", Outcome: "timeout"}, {ProxyID: "bbbbbbbb22222222", Outcome: "success", LatencyMillis: 180}}}}}
	text := overviewSwitchText(view)
	for _, value := range []string{"\u5019\u9009\u8282\u70b9\u660e\u663e\u66f4\u4f18", "\u8d85\u65f6", "\u6210\u529f"} {
		if !strings.Contains(text, value) {
			t.Fatalf("Chinese switch summary lost %q: %q", value, text)
		}
	}
	if strings.Contains(text, "materially better candidate") || strings.Contains(text, "timeout") {
		t.Fatalf("switch reason or outcome leaked English codes: %q", text)
	}
}

func TestLocalActiveSourceGUIStatus(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	view := newDesktopUI(t.Context(), "", app.NewWindow("ClashPulse"))
	state := core.Snapshot{ActiveSource: "local", Subscriptions: []core.SubscriptionSnapshot{{ID: "prior", Name: "private-path.yaml", Active: true}}}
	view.postSnapshot(state)
	fyne.DoAndWait(func() {})
	status := view.connection.Text
	if !strings.Contains(status, "local profile") || strings.Contains(status, "private-path.yaml") {
		t.Fatalf("unsafe GUI status: %q", status)
	}
	if title := profileTrayTitle(state); !strings.Contains(title, "local profile") || strings.Contains(title, "private-path.yaml") {
		t.Fatalf("unsafe tray title: %q", title)
	}
}

func TestConfigOverrideLogPanelShowsFixedReasonsOnly(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	view := newDesktopUI(t.Context(), "", app.NewWindow("ClashPulse"))
	if labels := rowLabels(view.overridesSection); !slices.Contains(labels, "No managed overrides") {
		t.Fatalf("empty override state = %v", labels)
	}
	if labels := rowLabels(view.views["Overview"]); slices.Contains(labels, "No managed overrides") {
		t.Fatalf("generated config changes still occupy the overview: %v", labels)
	}
	view.postSnapshot(core.Snapshot{ConfigOverrides: []core.ConfigOverrideSnapshot{{Key: "dns.listen", Change: "replaced"}, {Key: "password=private", Change: "added"}}})
	fyne.DoAndWait(func() {})
	got := strings.Join(rowLabels(view.overridesSection), "\n")
	if !strings.Contains(got, "dns.listen") || !strings.Contains(got, "loopback DNS") || strings.Contains(got, "password=private") {
		t.Fatalf("unsafe or missing GUI explanation: %q", got)
	}
	view.postSnapshot(core.Snapshot{Groups: []core.GroupSnapshot{{ID: "other"}}, ConfigOverrides: []core.ConfigOverrideSnapshot{{Key: "dns.listen", Change: "replaced"}}})
	fyne.DoAndWait(func() {})
	if labels := rowLabels(view.overridesSection); !slices.Contains(labels, "dns.listen") || !slices.Contains(labels, "Replaced") || !slices.Contains(labels, "loopback DNS listener") {
		t.Fatalf("unrelated update changed override explanation: %v", labels)
	}
}

func TestConfigOverrideLogPanelRowsDoNotOverlap(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	w := app.NewWindow("ClashPulse")
	w.Resize(fyne.NewSize(980, 700))
	view := newDesktopUI(t.Context(), "", w)
	view.postSnapshot(core.Snapshot{ConfigOverrides: []core.ConfigOverrideSnapshot{{Key: "mixed-port", Change: "replaced"}, {Key: "external-controller", Change: "replaced"}, {Key: "secret", Change: "added"}, {Key: "allow-lan", Change: "replaced"}, {Key: "dns.listen", Change: "replaced"}}})
	view.openActivity()
	view.activityTabs.SelectIndex(1)
	fyne.DoAndWait(func() {})
	_ = w.Canvas().Capture()
	if view.overridesRows.Size().Height < view.overridesRows.MinSize().Height {
		t.Fatalf("report rows clipped: allocated %v, need %v", view.overridesRows.Size(), view.overridesRows.MinSize())
	}
	var objects []fyne.CanvasObject
	for _, item := range view.overridesRows.Objects {
		if item.Visible() {
			objects = append(objects, item)
		}
	}
	if len(objects) != 5 {
		t.Fatalf("override rows = %d, want 5", len(objects))
	}
	for index := 1; index < len(objects); index++ {
		if objects[index].Position().Y < objects[index-1].Position().Y+objects[index-1].Size().Height {
			t.Fatalf("rows %d and %d overlap", index-1, index)
		}
	}
}

func TestConfigOverrideLogPanelFitsNarrowWindow(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	w := app.NewWindow("ClashPulse")
	w.Resize(fyne.NewSize(360, 540))
	view := newDesktopUI(t.Context(), "", w)
	view.postSnapshot(core.Snapshot{ConfigOverrides: []core.ConfigOverrideSnapshot{{Key: "external-controller", Change: "replaced"}}})
	view.openActivity()
	view.activityTabs.SelectIndex(1)
	fyne.DoAndWait(func() {})
	_ = w.Canvas().Capture()
	if view.overridesRows.Size().Width > w.Canvas().Size().Width {
		t.Fatalf("override report clipped horizontally: report %v, canvas %v", view.overridesRows.Size(), w.Canvas().Size())
	}
}

func TestDetailViewsExposeStateWithoutFailureSecrets(t *testing.T) {
	const sensitive = "https://user:secret@provider.example/subscription"
	sub := core.SubscriptionSnapshot{SourceHost: "provider.example", Enabled: true, Active: true, PendingActivation: true, LastCheck: 1700000000, LastSuccess: 1700000000, NextDue: 1700003600, HashPrefix: "abcdef", AppliedHashPrefix: "123456", LastFailure: sensitive, Usage: &core.UsageSnapshot{UploadedBytes: 12, DownloadedBytes: 8, TotalBytes: 100}}
	resource := core.ResourceSnapshot{ID: "cn", Kind: "rule-set", Format: "yaml", SourceHost: "provider.example", Enabled: true, Validated: true, HashPrefix: "fedcba", Destination: "cn.yaml", LastSuccess: 1700000000, NextDue: 1700003600, LastResult: sensitive}
	filter := core.FilterSnapshot{ResourceID: "cn", Target: "Proxy", SourceHost: "provider.example", Enabled: true, Validated: true, HashPrefix: "fedcba", Destination: "cn.yaml", LastFailure: sensitive}
	for _, detail := range []string{subscriptionDetails(sub), resourceDetails(resource), filterDetails(filter)} {
		if strings.Contains(detail, sensitive) || !strings.Contains(detail, "provider.example") {
			t.Fatalf("unsafe or missing source detail: %q", detail)
		}
	}
	if got := subscriptionDetails(sub); !strings.Contains(got, "Active (Needs attention)") || !strings.Contains(got, "abcdef") || !strings.Contains(got, "up 12") {
		t.Fatalf("subscription metadata missing: %q", got)
	}
}

// The header reports whether traffic goes through the proxy, not whether the
// in-process IPC link is up.
func TestProxyStatusReportsWhetherTrafficIsProxied(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state core.Snapshot
		want  string
	}{
		{"stopped", core.Snapshot{}, "Proxy stopped"},
		{"port only", core.Snapshot{ServiceRunning: true}, "Proxy off"},
		{"system proxy", core.Snapshot{ServiceRunning: true, SystemProxy: core.SystemProxySnapshot{Enabled: true, Active: true}}, "Proxy on: system proxy"},
		{"tun", core.Snapshot{ServiceRunning: true, Tun: core.TunSnapshot{Enabled: true, Active: true}}, "Proxy on: TUN"},
		{"both", core.Snapshot{ServiceRunning: true, SystemProxy: core.SystemProxySnapshot{Enabled: true, Active: true}, Tun: core.TunSnapshot{Enabled: true, Active: true}}, "Proxy on: system proxy + TUN"},
		{"requested", core.Snapshot{ServiceRunning: true, SystemProxy: core.SystemProxySnapshot{Enabled: true}}, "System proxy requested, not applied"},
		{"local", core.Snapshot{ServiceRunning: true, ActiveSource: "local", SystemProxy: core.SystemProxySnapshot{Enabled: true, Active: true}}, "Proxy on: system proxy - local profile"},
	} {
		if got := proxyStatus(tc.state); got != tc.want {
			t.Errorf("%s: status = %q, want %q", tc.name, got, tc.want)
		}
	}
	app := test.NewApp()
	defer app.Quit()
	view := newDesktopUI(t.Context(), "", app.NewWindow("ClashPulse"))
	view.postSnapshot(core.Snapshot{ServiceRunning: true})
	fyne.DoAndWait(func() {})
	if view.connection.Text != "Proxy off" {
		t.Fatalf("header = %q, want the proxy state", view.connection.Text)
	}
}

func overviewSwitchText(snapshot core.Snapshot) string {
	card := buildOverview(snapshot).Switch
	return strings.Join([]string{card.Title, card.Reason, card.Evidence}, " ")
}

// proxyRowText is what one proxy row shows, cell by cell.
type proxyRowText struct{ name, detail, state, badge string }

func proxyRowCells(row fyne.CanvasObject) proxyRowText {
	item := listItem[proxyItem](row)
	return proxyRowText{item.name.Text, item.detail.Text, item.state.Text, item.badge.text.Text}
}

func TestNotRunningGroupDisablesPickerAndSendsNothing(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	var sent []ipc.Command
	page := newProxyPage(func(c ipc.Command) { sent = append(sent, c) })
	page.update(core.Snapshot{
		Groups:  []core.GroupSnapshot{{ID: "g1", Type: "select", NotRunning: true, Proxies: []string{"p1"}}},
		Proxies: []core.ProxySnapshot{{GroupID: "g1", ID: "p1", Label: "node-a"}},
	})
	row := page.list.CreateItem()
	page.list.UpdateItem(0, row)
	if got := proxyRowCells(row); got.badge != localize.T("not running") {
		t.Fatalf("badge = %q", got.badge)
	}
	if page.groupMode.Text != localize.T("Mihomo is not running; selection is available once it starts") {
		t.Fatalf("mode text = %q", page.groupMode.Text)
	}
	page.list.Select(0)
	if len(sent) != 0 {
		t.Fatalf("select command sent while not running: %+v", sent)
	}
}

func TestGroupModeText(t *testing.T) {
	for _, c := range []struct {
		group core.GroupSnapshot
		want  string
	}{
		{core.GroupSnapshot{Type: "url-test"}, "Mihomo auto"},
		{core.GroupSnapshot{Type: "URLTest", IntervalSeconds: 300}, "Mihomo auto - tests every 300 s"},
		{core.GroupSnapshot{Type: "select", AutomationEnabled: true, IntervalSeconds: 300}, "Clashpulse auto"},
		{core.GroupSnapshot{Type: "Selector"}, "Manual"},
		{core.GroupSnapshot{Type: "fallback", IntervalSeconds: 300}, "Mihomo auto"},
		{core.GroupSnapshot{Type: "relay"}, ""},
	} {
		if got := groupModeText(c.group); got != c.want {
			t.Errorf("%+v: %q, want %q", c.group, got, c.want)
		}
	}
}

func TestAutomationToggleOnlyForSelectGroups(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	page := newProxyPage(nil)
	for _, c := range []struct {
		kind     string
		disabled bool
	}{{"select", false}, {"url-test", true}, {"fallback", true}} {
		page.update(core.Snapshot{Groups: []core.GroupSnapshot{{ID: "g", Type: c.kind, Proxies: []string{"p"}}}})
		if page.automation.Disabled() != c.disabled || page.automationHelp.Visible() != c.disabled {
			t.Errorf("%s: toggle disabled=%t help visible=%t", c.kind, page.automation.Disabled(), page.automationHelp.Visible())
		}
	}
	if page.automationHelp.Text != localize.T("Mihomo chooses this group's node.") {
		t.Fatalf("helper text = %q", page.automationHelp.Text)
	}
}
