package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/download"
	"github.com/fishman/clashpulse/internal/localtest"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/mihomo"
	"github.com/fishman/clashpulse/monitor"
	"github.com/fishman/clashpulse/resources"
	"github.com/fishman/clashpulse/subscriptions"
)

type staticRuntime struct {
	root, configDir, stateDir string
	ctx                       context.Context
	cancel                    context.CancelFunc
	service                   *runtimeService
	subscription              config.Subscription
	source                    *httptest.Server
	resourceFiles             map[string]string
	initialBodies             map[string][]byte
	updatedBodies             map[string][]byte
	startLog, mutationLog     string
	failValidation, failStart string
	proxyState, fakeLog       string
	// profile is the subscription body the source serves.
	profile *atomic.Pointer[string]
}

func newStaticRuntime(t *testing.T) *staticRuntime {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("fake Mihomo and GNOME proxy commands require Linux")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 unavailable for fake controller")
	}
	root := localtest.Dir(t)
	binDir := filepath.Join(root, "bin")
	if err := os.Mkdir(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	startLog := filepath.Join(root, "starts.jsonl")
	mutationLog := filepath.Join(root, "resource-mutated-while-running")
	fakeLog := filepath.Join(root, "mihomo.log")
	failValidation := filepath.Join(root, "reject-stable-validation")
	failStart := filepath.Join(root, "fail-next-start")
	proxyState := filepath.Join(root, "gsettings.json")
	initialProxy := map[string]string{
		"org.gnome.system.proxy mode": "'manual'", "org.gnome.system.proxy use-same-proxy": "false",
		"org.gnome.system.proxy.http host": "'192.0.2.1'", "org.gnome.system.proxy.http port": "8080",
		"org.gnome.system.proxy.https host": "'192.0.2.2'", "org.gnome.system.proxy.https port": "8443",
	}
	writeJSONFile(t, proxyState, initialProxy)
	t.Setenv("CLASHPULSE_FAKE_STARTS", startLog)
	t.Setenv("CLASHPULSE_FAKE_MUTATIONS", mutationLog)
	t.Setenv("CLASHPULSE_FAKE_PROXY_STATE", proxyState)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	gsettings := fmt.Sprintf(`#!%s
import json, os, sys
path = os.environ['CLASHPULSE_FAKE_PROXY_STATE']
args = sys.argv[1:]
schemas = {'org.gnome.system.proxy': ['mode', 'use-same-proxy'], 'org.gnome.system.proxy.http': ['host', 'port'], 'org.gnome.system.proxy.https': ['host', 'port'], 'org.gnome.system.proxy.socks': ['host', 'port']}
if os.getenv('CLASHPULSE_FAKE_GSETTINGS_NO_HTTPS_SCHEMA'):
    schemas.pop('org.gnome.system.proxy.https')
def read():
    return json.load(open(path))
def write(state):
    json.dump(state, open(path, 'w'))
if args[0] == 'list-schemas':
    print('\n'.join(schemas))
elif args[0] == 'get':
    print(read()[args[1] + ' ' + args[2]])
elif args[0] in ('set', 'reset'):
    marker = os.getenv('CLASHPULSE_FAKE_GSETTINGS_FAIL_ONCE')
    if args[1] == 'org.gnome.system.proxy.https' and args[2] == 'port' and marker and os.path.exists(marker):
        os.remove(marker)
        sys.exit(1)
    state = read()
    if args[0] == 'set':
        state[args[1] + ' ' + args[2]] = args[3]
    else:
        state.pop(args[1] + ' ' + args[2], None)
    write(state)
`, python)
	if err := os.WriteFile(filepath.Join(binDir, "gsettings"), []byte(gsettings), 0o700); err != nil {
		t.Fatal(err)
	}
	binary := staticFakeMihomo(t, root, python, failValidation, failStart, fakeLog, startLog, mutationLog)
	resourceFiles := map[string]string{
		"list-a": filepath.Join(root, "list-a.txt"),
		"list-b": filepath.Join(root, "list-b.txt"),
	}
	initialBodies := map[string][]byte{"list-a": []byte("example.com\n"), "list-b": []byte("other.example\n")}
	updatedBodies := map[string][]byte{"list-a": []byte("updated.example\n"), "list-b": []byte("changed.example\n")}
	for id, path := range resourceFiles {
		if err := os.WriteFile(path, initialBodies[id], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	configDir, stateDir := filepath.Join(root, "config"), filepath.Join(root, "state")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(filepath.Join(configDir, "config.toml"), []byte(fmt.Sprintf("[mihomo]\nbinary = %q\nmixed_port = %d\n[monitor]\nenabled = false\n[system_proxy]\nenabled = true\n", binary, freeLoopbackPort(t)))); err != nil {
		t.Fatal(err)
	}
	resourceTOML := fmt.Sprintf("[[resource]]\nid = \"list-a\"\nkind = \"rule-set\"\nformat = \"text\"\nrule_type = \"domain\"\nurl = %q\nenabled = true\n\n[[resource]]\nid = \"list-b\"\nkind = \"rule-set\"\nformat = \"text\"\nrule_type = \"domain\"\nurl = %q\nenabled = true\n", resourceFiles["list-a"], resourceFiles["list-b"])
	if err := config.Write(filepath.Join(configDir, "resources.toml"), []byte(resourceTOML)); err != nil {
		t.Fatal(err)
	}
	filtersTOML := "[[filter]]\nid = \"filter-a\"\nresource = \"list-a\"\nformat = \"text\"\ntarget = \"select-main\"\nenabled = true\n\n[[filter]]\nid = \"filter-b\"\nresource = \"list-b\"\nformat = \"text\"\ntarget = \"select-main\"\nenabled = true\n"
	if err := config.Write(filepath.Join(configDir, "filters.toml"), []byte(filtersTOML)); err != nil {
		t.Fatal(err)
	}
	profile := new(atomic.Pointer[string])
	profile.Store(new(twoNodeProfile))
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(*profile.Load())) }))
	t.Cleanup(source.Close)
	subscription := config.Subscription{ID: "daily", URL: source.URL, Enabled: true, AllowHTTP: true, Timeout: 2 * time.Second, Route: string(download.Direct)}
	if err := config.Write(filepath.Join(configDir, "subscriptions.toml"), []byte(fmt.Sprintf("[[subscription]]\nid = \"daily\"\nurl = %q\nenabled = true\nallow_http = true\ntimeout = \"2s\"\nroute = \"direct\"\n", source.URL))); err != nil {
		t.Fatal(err)
	}
	initial, err := config.Load(configDir)
	if err != nil {
		t.Fatal(err)
	}
	service, err := newRuntimeService(configDir, stateDir, initial)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	server, err := ipc.NewServer(ipc.ServerOptions{Endpoint: filepath.Join(root, "socket", "ipc.sock"), Handler: func(context.Context, ipc.Command) error { return nil }, InitialSnapshot: service.snapshot})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	service.server, service.processCtx = server, ctx
	service.subScheduler = subscriptions.NewScheduler(service.subs, 1)
	h := &staticRuntime{
		root: root, configDir: configDir, stateDir: stateDir, ctx: ctx, cancel: cancel, service: service,
		subscription: subscription, source: source, resourceFiles: resourceFiles,
		initialBodies: initialBodies, updatedBodies: updatedBodies, startLog: startLog, mutationLog: mutationLog,
		failValidation: failValidation, failStart: failStart, proxyState: proxyState, fakeLog: fakeLog, profile: profile,
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 6*time.Second)
		defer done()
		if service.controller != nil || service.proxyActive {
			_ = service.stop(cleanup)
		}
		_ = server.Close()
		cancel()
	})
	return h
}

func (h *staticRuntime) activate(t *testing.T) {
	t.Helper()
	if configured := h.service.store.Snapshot().Resources; len(configured) != 2 || !configured[0].Enabled || !configured[1].Enabled {
		t.Fatalf("lifecycle resources = %+v", configured)
	}
	if _, err := h.service.subs.RefreshWith(h.ctx, h.subscription); err != nil {
		t.Fatal(err)
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandActivateSubscription, SubscriptionID: h.subscription.ID}); err != nil {
		detail, _ := os.ReadFile(h.fakeLog)
		t.Fatalf("activate subscription: %v: %s", err, detail)
	}
	if h.service.controller == nil || !h.service.proxyActive {
		t.Fatal("activation did not leave a ready runtime and active system proxy")
	}
	if _, err := os.Stat(filepath.Join(h.service.registry.Home(), ".resources.txn")); !os.IsNotExist(err) {
		t.Fatalf("activation left an unfinished resource transaction: %v", err)
	}
}

// freeLoopbackPort is a currently unused loopback port, so a test never
// depends on the fixed default being free on the host.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestMixedPortFollowsConfigAndMovesSystemProxy(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	assertPort := func(want int) {
		t.Helper()
		if got, err := mihomo.MixedPort(h.service.generated); err != nil || got != want {
			t.Fatalf("running mixed port = %d, %v; want %d", got, err, want)
		}
		state := readJSONFile(t, h.proxyState)
		for _, schema := range []string{"http", "https", "socks"} {
			if got := state["org.gnome.system.proxy."+schema+" port"]; got != strconv.Itoa(want) {
				t.Fatalf("%s system proxy port = %q, want %d", schema, got, want)
			}
		}
	}
	assertPort(h.service.store.Snapshot().Mihomo.MixedPort)

	moved := uint32(freeLoopbackPort(t))
	if err := h.service.patchSettings(h.ctx, &ipc.ConfigPatch{MixedPort: &moved}); err != nil {
		t.Fatal(err)
	}
	assertPort(int(moved))
	if got := h.service.stateSnapshot().MixedPort; got != int(moved) {
		t.Fatalf("snapshot mixed port = %d", got)
	}
}

func TestMixedPortInUseKeepsPriorRuntime(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	before := bytes.Clone(h.service.generated)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := uint32(busy.Addr().(*net.TCPAddr).Port)
	err = h.service.patchSettings(h.ctx, &ipc.ConfigPatch{MixedPort: &port})
	if public, ok := core.PublicActivation(err); !ok || public.Stage != core.ActivationMixedPort {
		t.Fatalf("busy mixed port error = %v", err)
	}
	if h.service.controller == nil || !bytes.Equal(h.service.generated, before) || !h.service.proxyActive {
		t.Fatal("busy mixed port replaced the running runtime")
	}
}

func (h *staticRuntime) setUpdatedSources(t *testing.T) {
	t.Helper()
	for id, path := range h.resourceFiles {
		if err := os.WriteFile(path, h.updatedBodies[id], 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStaticResourcesPromoteAfterQuiesce(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: opaqueID("select-main"), ChoiceID: opaqueID("node-b")}); err != nil {
		t.Fatal(err)
	}
	pathsBefore, err := h.service.registry.Paths(h.service.store.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	generatedBefore, err := os.ReadFile(filepath.Join(h.stateDir, "generated.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	proxyBefore := readJSONFile(t, h.proxyState)
	h.setUpdatedSources(t)
	prepared, err := h.service.prepareResourceRefresh(h.ctx, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	for id, path := range pathsBefore {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(h.initialBodies[id]) {
			t.Fatalf("stable %s changed before apply: %q, %v", id, data, err)
		}
	}
	if err := h.service.applyPreparedResourceRefresh(h.ctx, prepared); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(h.mutationLog); !os.IsNotExist(err) {
		t.Fatalf("resource bytes changed while the prior Mihomo process was running: %v", err)
	}
	pathsAfter, err := h.service.registry.Paths(h.service.store.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for id, path := range pathsBefore {
		if pathsAfter[id] != path || filepath.Dir(path) != h.service.registry.Home() {
			t.Fatalf("%s path changed: %q -> %q", id, path, pathsAfter[id])
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(h.updatedBodies[id]) {
			t.Fatalf("promoted %s = %q, err = %v", id, data, err)
		}
		if !strings.Contains(string(h.service.generated), path) {
			t.Fatalf("generated config does not use stable %s path %q: %s", id, path, h.service.generated)
		}
	}
	if string(generatedBefore) != string(h.service.generated) {
		t.Fatal("resource-only update changed stable generated paths")
	}
	starts := readStartRecords(t, h.startLog)
	if len(starts) != 2 {
		t.Fatalf("resource update did not restart Mihomo once: %d starts", len(starts))
	}
	if h.service.controller == nil || !h.service.proxyActive || h.service.groups[opaqueID("select-main")].Selected != "node-b" {
		t.Fatalf("runtime state after promotion = controller:%v proxy:%v groups:%+v", h.service.controller != nil, h.service.proxyActive, h.service.groups)
	}
	if !equalJSONMap(proxyBefore, readJSONFile(t, h.proxyState)) {
		t.Fatalf("system proxy changed across successful replacement: before=%v after=%v", proxyBefore, readJSONFile(t, h.proxyState))
	}
}

func TestStaticResourceFailureRestoresRuntime(t *testing.T) {
	for _, test := range []struct {
		name   string
		marker func(*staticRuntime) string
		stage  core.ActivationStage
	}{
		{name: "final path validation", marker: func(h *staticRuntime) string { return h.failValidation }, stage: core.ActivationConfigValidation},
		{name: "controller readiness", marker: func(h *staticRuntime) string { return h.failStart }, stage: core.ActivationControllerReadiness},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newStaticRuntime(t)
			h.activate(t)
			if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: opaqueID("select-main"), ChoiceID: opaqueID("node-b")}); err != nil {
				t.Fatal(err)
			}
			paths, err := h.service.registry.Paths(h.service.store.Snapshot())
			if err != nil {
				t.Fatal(err)
			}
			beforeGenerated, err := os.ReadFile(filepath.Join(h.stateDir, "generated.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			beforeManifest, err := os.ReadFile(filepath.Join(h.service.registry.Home(), ".resources.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, beforeProfile, err := h.service.subs.ActiveProfile()
			if err != nil {
				t.Fatal(err)
			}
			proxyBefore := readJSONFile(t, h.proxyState)
			h.setUpdatedSources(t)
			prepared, err := h.service.prepareResourceRefresh(h.ctx, []string{"list-a", "list-b"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(test.marker(h), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = h.service.applyPreparedResourceRefresh(h.ctx, prepared)
			public, ok := core.PublicActivation(err)
			if err == nil || !ok || public.Stage != test.stage {
				t.Fatalf("resource failure stage = %v, want %s", err, test.stage)
			}
			for id, path := range paths {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != string(h.initialBodies[id]) {
					t.Fatalf("failed replacement changed %s: %q, %v", id, data, err)
				}
			}
			afterManifest, err := os.ReadFile(filepath.Join(h.service.registry.Home(), ".resources.json"))
			if err != nil || string(afterManifest) != string(beforeManifest) {
				t.Fatalf("failed replacement changed manifest: %v", err)
			}
			afterGenerated, err := os.ReadFile(filepath.Join(h.stateDir, "generated.yaml"))
			if err != nil || string(afterGenerated) != string(beforeGenerated) || string(h.service.generated) != string(beforeGenerated) {
				t.Fatalf("failed replacement changed generated config: %v", err)
			}
			_, afterProfile, err := h.service.subs.ActiveProfile()
			if err != nil || string(afterProfile) != string(beforeProfile) {
				t.Fatalf("failed replacement changed active profile: %v", err)
			}
			if h.service.controller == nil || !h.service.proxyActive || h.service.groups[opaqueID("select-main")].Selected != "node-b" {
				t.Fatalf("failed replacement did not restore runtime: controller:%v proxy:%v groups:%+v", h.service.controller != nil, h.service.proxyActive, h.service.groups)
			}
			if !equalJSONMap(proxyBefore, readJSONFile(t, h.proxyState)) {
				t.Fatalf("failed replacement changed System Proxy: before=%v after=%v", proxyBefore, readJSONFile(t, h.proxyState))
			}
			if _, err := os.Stat(h.mutationLog); !os.IsNotExist(err) {
				t.Fatalf("resource bytes changed while prior Mihomo was running: %v", err)
			}
		})
	}
}

func TestStopKeepsSystemProxySettingForNextStart(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if !h.service.snapshot.SystemProxy.Active {
		t.Fatal("fixture did not apply the system proxy")
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandStop}); err != nil {
		t.Fatal(err)
	}
	if state := readJSONFile(t, h.proxyState); len(state) != 0 {
		t.Fatalf("stopped service left OS proxy settings: %v", state)
	}
	if h.service.snapshot.ServiceRunning || h.service.snapshot.SystemProxy.Active || !h.service.snapshot.SystemProxy.Enabled {
		t.Fatalf("stopped service proxy state = %+v, want enabled and inactive", h.service.snapshot.SystemProxy)
	}
	settings, err := config.Load(h.configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.App.SystemProxy.Enabled {
		t.Fatal("stop turned off the persisted system proxy setting")
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandStart}); err != nil {
		t.Fatal(err)
	}
	if !h.service.snapshot.ServiceRunning || !h.service.snapshot.SystemProxy.Active || len(readJSONFile(t, h.proxyState)) == 0 {
		t.Fatal("starting the service again did not reapply the system proxy")
	}
}

func TestAutomaticLowerLatencySwitchQueuesNotificationAfterSelection(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	groupID := opaqueID("select-main")
	h.service.automation[groupID] = true
	decision := monitor.Decision{
		Switch: true, LowerLatency: true, Group: "select-main", Old: "node-a", New: "node-b", Reason: monitor.ReasonSwitchCandidate,
		Evidence: []monitor.Sample{
			{Group: "select-main", Proxy: "node-a", Latency: 900 * time.Millisecond, Outcome: monitor.OutcomeSuccess},
			{Group: "select-main", Proxy: "node-b", Latency: 500 * time.Millisecond, Outcome: monitor.OutcomeSuccess},
		},
	}
	h.service.acceptBatch(h.ctx, monitor.Batch{Decisions: []monitor.Decision{decision}})
	if selected := h.service.groups[groupID].Selected; selected != "node-b" {
		t.Fatalf("controller selection = %q, want lower-latency candidate", selected)
	}
	select {
	case <-h.service.improvementNotifications:
	default:
		t.Fatal("successful lower-latency switch did not queue notification")
	}
	decision.LowerLatency = false
	decision.Old, decision.New = "node-b", "node-a"
	h.service.acceptBatch(h.ctx, monitor.Batch{Decisions: []monitor.Decision{decision}})
	if h.service.groups[groupID].Selected != "node-a" {
		t.Fatal("valid non-improvement switch was not applied")
	}
	select {
	case <-h.service.improvementNotifications:
		t.Fatal("switch without measured improvement queued notification")
	default:
	}
}

func TestAutoFastestToggleAutomatesEveryManagedGroup(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	groupID := opaqueID("select-main")
	h.service.manualOverride[groupID] = true
	set := func(enabled bool) {
		t.Helper()
		if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSetAutoFastest, Automation: &ipc.AutomationSetting{Enabled: enabled}}); err != nil {
			t.Fatal(err)
		}
	}

	set(true)
	settings := h.service.store.Snapshot().Monitor
	if !settings.Enabled || settings.SwitchPolicy != monitor.SwitchLowestLatency || len(settings.AutomatedGroups) != 1 || settings.AutomatedGroups[0] != groupID {
		t.Fatalf("auto fastest on: monitor = %+v", settings)
	}
	if !h.service.automation[groupID] || h.service.manualOverride[groupID] {
		t.Fatal("auto fastest on left the group under manual override")
	}
	if !h.service.stateSnapshot().Monitor.AutoFastest {
		t.Fatal("snapshot does not report auto fastest")
	}

	set(false)
	settings = h.service.store.Snapshot().Monitor
	if len(settings.AutomatedGroups) != 0 || h.service.automation[groupID] || h.service.stateSnapshot().Monitor.AutoFastest {
		t.Fatalf("auto fastest off: monitor = %+v automation = %t", settings, h.service.automation[groupID])
	}
	if settings.SwitchPolicy != monitor.SwitchLowestLatency {
		t.Fatal("turning auto fastest off changed the switch policy")
	}
}

func TestStaticSystemProxyApplyFailureReportsSafeStage(t *testing.T) {
	h := newStaticRuntime(t)
	marker := filepath.Join(h.root, "fail-proxy-once")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLASHPULSE_FAKE_GSETTINGS_FAIL_ONCE", marker)
	if _, err := h.service.subs.RefreshWith(h.ctx, h.subscription); err != nil {
		t.Fatal(err)
	}
	err := h.service.subs.Activate(h.ctx, h.subscription.ID)
	public, ok := core.PublicActivation(err)
	if !ok || public.Stage != core.ActivationSystemProxy || h.service.controller != nil || h.service.proxyActive {
		t.Fatalf("failed proxy activation state = %v, controller=%t proxy=%t", err, h.service.controller != nil, h.service.proxyActive)
	}

	if left := readJSONFile(t, h.proxyState); len(left) != 0 {
		t.Fatalf("failed System Proxy Apply left settings behind: %v", left)
	}
}

func TestStaticUnsupportedSystemProxyEnvironmentReportsEnvironment(t *testing.T) {
	h := newStaticRuntime(t)
	t.Setenv("CLASHPULSE_FAKE_GSETTINGS_NO_HTTPS_SCHEMA", "1")
	if _, err := h.service.subs.RefreshWith(h.ctx, h.subscription); err != nil {
		t.Fatal(err)
	}
	h.service.runIntent(h.ctx, ipc.Command{Kind: ipc.CommandActivateSubscription, SubscriptionID: h.subscription.ID})

	want := core.ActivationSystemProxyUnsupported.Message()
	errors := h.service.snapshot.Errors
	diagnostics := h.service.snapshot.Diagnostics
	if len(errors) != 1 || errors[0].Message != want || errors[0].SourceID != h.subscription.ID {
		t.Fatalf("unsupported session issue = %+v", errors)
	}
	if len(diagnostics) != 1 || diagnostics[0].Message != want {
		t.Fatalf("unsupported session diagnostic = %+v", diagnostics)
	}
	if h.service.controller != nil || h.service.proxyActive {
		t.Fatalf("unsupported session left runtime: controller=%t proxy=%t", h.service.controller != nil, h.service.proxyActive)
	}
}
func TestLocalProfileResourceFailureReportsStableID(t *testing.T) {
	h := newStaticRuntime(t)
	profile := filepath.Join(h.root, "source with password=private.yaml")
	if err := os.WriteFile(profile, []byte(oneNodeProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.resourceFiles["list-a"]); err != nil {
		t.Fatal(err)
	}
	err := RunFileAt(h.ctx, h.configDir, h.stateDir, filepath.Join(h.root, "socket", "local.sock"), profile, nil)
	public, ok := core.PublicActivation(err)
	if !ok || public.Stage != core.ActivationResources || public.ResourceID != "list-a" || strings.Contains(err.Error(), "private") {
		t.Fatalf("managed resource failure lost safe identity: %v", err)
	}
}
func TestLocalActiveSourceDoesNotMarkSavedSubscriptionRunning(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	h.service.localProfile = []byte(oneNodeProfile)
	state := h.service.stateSnapshot()
	if state.ActiveSource != "local" || len(state.Subscriptions) != 1 || state.Subscriptions[0].Active {
		t.Fatalf("local source was shown as active subscription: %+v", state.Subscriptions)
	}
}

func TestLocalProfileSystemProxyResetOnCancel(t *testing.T) {
	h := newStaticRuntime(t)
	profile := filepath.Join(h.root, "local.yaml")
	if err := os.WriteFile(profile, []byte(oneNodeProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	before := readJSONFile(t, h.proxyState)
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	ready, done := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		done <- RunFileAt(ctx, h.configDir, h.stateDir, filepath.Join(h.root, "socket", "local.sock"), profile, func() error { ready <- struct{}{}; return nil })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("local activation failed: %v", err)
	case <-time.After(6 * time.Second):
		t.Fatal("local controller not ready")
	}
	if equalJSONMap(before, readJSONFile(t, h.proxyState)) {
		t.Fatal("requested System Proxy never applied")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("local shutdown: %v", err)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("local shutdown blocked")
	}
	if left := readJSONFile(t, h.proxyState); len(left) != 0 {
		t.Fatalf("local shutdown did not reset System Proxy: %v", left)
	}
}

func TestLocalReadinessAndProxyRollbackFailureReportsRollback(t *testing.T) {
	h := newStaticRuntime(t)
	profile := filepath.Join(h.root, "local.yaml")
	if err := os.WriteFile(profile, []byte(oneNodeProfile), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(h.root, "fail-restore-once")
	t.Setenv("CLASHPULSE_FAKE_GSETTINGS_FAIL_ONCE", marker)
	err := RunFileAt(h.ctx, h.configDir, h.stateDir, filepath.Join(h.root, "socket", "local.sock"), profile, func() error {
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			return err
		}
		return errors.New("password=private")
	})
	public, ok := core.PublicActivation(err)
	if !ok || public.Stage != core.ActivationRollback || strings.Contains(err.Error(), "password=private") {
		t.Fatalf("failed cleanup was masked: %v (cause: %v)", err, errors.Unwrap(err))
	}
}

func localStaticRuntime(t *testing.T) *staticRuntime {
	t.Helper()
	h := newStaticRuntime(t)
	h.service.localProfile = []byte("proxies:\n  - name: local-only\n    type: direct\nproxy-groups:\n  - name: select-main\n    type: select\n    proxies: [local-only]\n")
	file, err := os.CreateTemp(h.stateDir, "generated-local-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	h.service.generatedPath = file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.service.start(h.ctx); err != nil {
		t.Fatalf("start local profile: %v", err)
	}
	return h
}

func TestLocalProfileResourceRefresh(t *testing.T) {
	h := localStaticRuntime(t)
	before, err := os.ReadFile(h.service.configPath())
	if err != nil {
		t.Fatal(err)
	}
	h.setUpdatedSources(t)
	prepared, err := h.service.prepareResourceRefresh(h.ctx, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.service.applyPreparedResourceRefresh(h.ctx, prepared); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(h.service.configPath())
	if err != nil || !bytes.Equal(before, after) || h.service.controller == nil || h.service.localProfile == nil {
		t.Fatalf("local resource refresh lost runtime: %v", err)
	}
	for id, path := range h.resourceFiles {
		body, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(body, h.updatedBodies[id]) {
			t.Fatalf("updated %s = %q, %v", id, body, err)
		}
	}
	if due, _ := h.service.resourceDeadlines(time.Now()); due.IsZero() {
		t.Fatal("local source disabled resource schedule")
	}
}

func TestConfigOverrideHiddenDuringPendingAndFailedRollback(t *testing.T) {
	h := localStaticRuntime(t)
	other := []byte(oneNodeProfile)
	if err := h.service.applyGenerated(h.ctx, other); err != nil {
		t.Fatalf("candidate apply: %v", err)
	}
	if h.service.controller == nil || len(h.service.stateSnapshot().ConfigOverrides) != 0 {
		t.Fatal("candidate runtime exposed previous source override report before durable commit")
	}
	marker := filepath.Join(h.root, "fail-proxy-restore-once")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLASHPULSE_FAKE_GSETTINGS_FAIL_ONCE", marker)
	if err := h.service.restoreActivation(h.ctx, h.service.localProfile); err == nil {
		t.Fatal("candidate unexpectedly restored previous runtime")
	}
	if h.service.controller != nil && len(h.service.stateSnapshot().ConfigOverrides) != 0 {
		t.Fatal("failed rollback exposed prior source override report on candidate runtime")
	}
}

func TestLocalProfileRollbackAfterSubscriptionFailure(t *testing.T) {
	h := localStaticRuntime(t)
	h.service.localProfile = append(bytes.Clone(h.service.localProfile), []byte("mixed-port: 7890\n")...)
	if err := h.service.start(h.ctx); err != nil {
		t.Fatalf("restart local profile with source port: %v", err)
	}
	localReport := append([]core.ConfigOverrideSnapshot(nil), h.service.stateSnapshot().ConfigOverrides...)
	localPort := false
	for _, change := range localReport {
		if change.Key == "mixed-port" && change.Change == "replaced" {
			localPort = true
		}
	}
	if !localPort {
		t.Fatalf("source port override not explained: %+v", localReport)
	}
	localPath, localBytes := h.service.generatedPath, bytes.Clone(h.service.localProfile)
	generated, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.subs.RefreshWith(h.ctx, h.subscription); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.failStart, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err = h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandActivateSubscription, SubscriptionID: h.subscription.ID})
	if err == nil || h.service.controller == nil || h.service.generatedPath != localPath || !bytes.Equal(localBytes, h.service.localProfile) {
		t.Fatalf("failed subscription activation lost local source: %v", err)
	}
	if source := h.service.stateSnapshot().ActiveSource; source != "local" {
		t.Fatalf("failed activation source = %q", source)
	}
	if !reflect.DeepEqual(localReport, h.service.stateSnapshot().ConfigOverrides) {
		t.Fatal("failed activation replaced prior effective config explanation")
	}
	if body, err := os.ReadFile(localPath); err != nil || !bytes.Equal(body, generated) {
		t.Fatalf("failed activation changed local config: %q, %v", body, err)
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandActivateSubscription, SubscriptionID: h.subscription.ID}); err != nil {
		t.Fatalf("valid subscription activation: %v", err)
	}
	if h.service.localProfile != nil || h.service.generatedPath != "" {
		t.Fatal("subscription activation retained local source")
	}
	if source := h.service.stateSnapshot().ActiveSource; source != "subscription" {
		t.Fatalf("committed activation source = %q", source)
	}
	portAdded := false
	for _, change := range h.service.stateSnapshot().ConfigOverrides {
		if change.Key == "mixed-port" && change.Change == "added" {
			portAdded = true
		}
	}
	if !portAdded {
		t.Fatalf("committed subscription retained local override report: %+v", h.service.stateSnapshot().ConfigOverrides)
	}
	if _, err := os.Stat(localPath); !os.IsNotExist(err) {
		t.Fatalf("local config survived subscription cutover: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.stateDir, "generated.yaml")); err != nil {
		t.Fatalf("durable config missing: %v", err)
	}
	if err := h.service.stop(h.ctx); err != nil {
		t.Fatal(err)
	}
	if len(h.service.stateSnapshot().ConfigOverrides) != 0 {
		t.Fatal("stopped service exposed previous effective config explanation")
	}
}

func TestLocalResourceActivationRollbackRestoresDurableConfig(t *testing.T) {
	h := localStaticRuntime(t)
	h.setUpdatedSources(t)
	intent := h.service.store.Snapshot()
	plan, err := h.service.registry.StageDue(h.ctx, intent, download.Direct, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	profile := []byte(oneNodeProfile)
	if err := plan.Validate(func(home string, paths map[string]string) error {
		_, err := h.service.validatedCandidate(h.ctx, profile, intent, home, paths, h.service.cap)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.service.applyResourcePlan(h.ctx, plan, profile, h.service.cap, true); err != nil {
		t.Fatalf("resource activation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.stateDir, "generated.yaml")); err != nil {
		t.Fatalf("candidate durable config missing: %v", err)
	}
	backup := h.service.activationBackup
	h.service.activationBackup = nil
	rollbackErr := h.service.restoreResourceRuntime(h.ctx, backup, errors.New("proxy selection failed"), true)
	if rollbackErr == nil {
		t.Fatal("rollback lost original failure")
	}
	if _, err := os.Stat(filepath.Join(h.stateDir, "generated.yaml")); !os.IsNotExist(err) {
		t.Fatalf("rollback retained candidate durable config: %v", err)
	}
	if h.service.controller == nil || h.service.localProfile == nil || h.service.generatedPath == "" {
		t.Fatalf("rollback did not restore local runtime: %v", rollbackErr)
	}
}

func TestResourceRollbackFailureReportsRollbackStage(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.stop(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.setUpdatedSources(t)
	plan, err := h.service.registry.StageDue(h.ctx, h.service.store.Snapshot(), download.Direct, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.ValidateResources(); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.service.registry.Home(), ".resources.txn")); err != nil {
		t.Fatal(err)
	}
	cause := core.WrapActivation(core.ActivationConfigValidation, errors.New("candidate rejected"))
	err = h.service.restoreResourceRuntime(h.ctx, &runtimeBackup{resourcePlan: plan}, cause, true)
	public, ok := core.PublicActivation(err)
	if !ok || public.Stage != core.ActivationRollback {
		t.Fatalf("failed rollback concealed its stage: %v", err)
	}
}

func TestStaticJournalRecoversBeforeStart(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.stop(h.ctx); err != nil {
		t.Fatal(err)
	}
	beforeManifest, err := os.ReadFile(filepath.Join(h.service.registry.Home(), ".resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	h.setUpdatedSources(t)
	plan, err := h.service.registry.StageDue(h.ctx, h.service.store.Snapshot(), download.Direct, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.ValidateResources(); err != nil {
		t.Fatal(err)
	}
	stablePaths, err := plan.Commit()
	if err != nil {
		t.Fatal(err)
	}
	for id, path := range stablePaths {
		if err := replaceStaticFile(path, h.initialBodies[id]); err != nil {
			t.Fatal(err)
		}
		break
	}
	if _, err := h.service.registry.Paths(h.service.store.Snapshot()); err == nil {
		t.Fatal("resolved a partially promoted resource set")
	}
	if err := os.WriteFile(h.startLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	initial, err := config.Load(h.configDir)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := newRuntimeService(h.configDir, h.stateDir, initial)
	if err != nil {
		t.Fatal(err)
	}
	restarted.processCtx = h.ctx
	restarted.subScheduler = subscriptions.NewScheduler(restarted.subs, 1)
	restarted.server, err = ipc.NewServer(ipc.ServerOptions{Endpoint: filepath.Join(h.root, "restart.sock"), Handler: func(context.Context, ipc.Command) error { return nil }, InitialSnapshot: restarted.snapshot})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if restarted.controller != nil || restarted.proxyActive {
			cleanup, done := context.WithTimeout(context.Background(), 6*time.Second)
			defer done()
			_ = restarted.stop(cleanup)
		}
		_ = restarted.server.Close()
	})
	if err := restarted.start(h.ctx); err != nil {
		t.Fatal(err)
	}
	recoveredManifest, err := os.ReadFile(filepath.Join(h.service.registry.Home(), ".resources.json"))
	if err != nil || string(recoveredManifest) != string(beforeManifest) {
		t.Fatalf("startup did not restore prior manifest before Mihomo start: %v", err)
	}
	starts := readStartRecords(t, h.startLog)
	fileA := resources.ManagedFilename(config.Resource{ID: "list-a", Kind: config.ResourceRuleSet, Format: config.FormatText, RuleType: config.RuleDomain})
	fileB := resources.ManagedFilename(config.Resource{ID: "list-b", Kind: config.ResourceRuleSet, Format: config.FormatText, RuleType: config.RuleDomain})
	if len(starts) != 1 || starts[0][fileA] != hash(h.initialBodies["list-a"]) || starts[0][fileB] != hash(h.initialBodies["list-b"]) {
		t.Fatalf("Mihomo startup observed unrecovered resource bytes: %v", starts)
	}
}

func TestStaticActivationJournalRestoresPriorSelection(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.stop(h.ctx); err != nil {
		t.Fatal(err)
	}
	next := h.subscription
	next.ID = "next"
	if err := config.Write(filepath.Join(h.configDir, "subscriptions.toml"), []byte(fmt.Sprintf("[[subscription]]\nid = \"daily\"\nurl = %q\nenabled = true\nallow_http = true\ntimeout = \"2s\"\nroute = \"direct\"\n\n[[subscription]]\nid = \"next\"\nurl = %q\nenabled = true\nallow_http = true\ntimeout = \"2s\"\nroute = \"direct\"\n", h.source.URL, h.source.URL))); err != nil {
		t.Fatal(err)
	}
	intent, err := config.Load(h.configDir)
	if err != nil {
		t.Fatal(err)
	}
	h.service.store.Replace(intent)
	if err := h.service.syncSubscriptions(intent); err != nil {
		t.Fatal(err)
	}
	if _, err := h.service.subs.RefreshWith(h.ctx, next); err != nil {
		t.Fatal(err)
	}
	subscriptionDir := filepath.Join(h.stateDir, "subscriptions")
	activePath := filepath.Join(subscriptionDir, "active.json")
	previous, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	var prior struct {
		ID            string `json:"id"`
		ProfileHash   string `json:"profile_hash"`
		CandidateHash string `json:"candidate_hash"`
	}
	if err := json.Unmarshal(previous, &prior); err != nil {
		t.Fatal(err)
	}
	h.setUpdatedSources(t)
	plan, err := h.service.registry.StageDue(h.ctx, h.service.store.Snapshot(), download.Direct, []string{"list-a", "list-b"})
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.ValidateResources(); err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Commit(); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(h.service.registry.Home(), ".resources.json"))
	if err != nil {
		t.Fatal(err)
	}
	var resourceVersion struct {
		CommitID string `json:"commit_id"`
	}
	if err := json.Unmarshal(manifest, &resourceVersion); err != nil {
		t.Fatal(err)
	}
	var pending map[string]string
	if err := json.Unmarshal(previous, &pending); err != nil {
		t.Fatal(err)
	}
	pending["resource_commit_id"] = resourceVersion.CommitID
	pendingBytes, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Write(filepath.Join(subscriptionDir, ".activation-pending.json"), pendingBytes); err != nil {
		t.Fatal(err)
	}
	nextRecord, err := os.ReadFile(filepath.Join(subscriptionDir, next.ID, "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Hash          string `json:"hash"`
		CandidateHash string `json:"candidate_hash"`
	}
	if err := json.Unmarshal(nextRecord, &record); err != nil {
		t.Fatal(err)
	}
	marker, err := json.Marshal(map[string]string{"id": next.ID, "profile_hash": record.Hash, "candidate_hash": record.CandidateHash})
	if err != nil {
		t.Fatal(err)
	}
	if err := config.Write(activePath, marker); err != nil {
		t.Fatal(err)
	}
	initial, err := config.Load(h.configDir)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := newRuntimeService(h.configDir, h.stateDir, initial)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := restarted.subs.ActiveID(); err != nil || id != prior.ID {
		t.Fatalf("startup kept unaccepted subscription %q: %v", id, err)
	}
	paths, err := restarted.registry.Paths(initial)
	if err != nil {
		t.Fatal(err)
	}
	for id, path := range paths {
		if body, err := os.ReadFile(path); err != nil || string(body) != string(h.initialBodies[id]) {
			t.Fatalf("startup selected prior subscription with changed %s bytes: %q, %v", id, body, err)
		}
	}
	if _, err := os.Stat(filepath.Join(subscriptionDir, ".activation-pending.json")); !os.IsNotExist(err) {
		t.Fatalf("reconciled activation marker remains: %v", err)
	}
}

func staticFakeMihomo(t *testing.T, root, python, failValidation, failStart, fakeLog, startLog, mutationLog string) string {
	t.Helper()
	server := filepath.Join(root, "static-fake.py")
	source := `import hashlib, http.server, json, os, re, socketserver, subprocess, sys, threading, time
if sys.argv[1] == '--watch':
    pid, paths, initial, marker = int(sys.argv[2]), json.loads(sys.argv[3]), json.loads(sys.argv[4]), sys.argv[5]
    while True:
        try: os.kill(pid, 0)
        except OSError: break
        current = {p: hashlib.sha256(open(p,'rb').read()).hexdigest() for p in paths if os.path.isfile(p)}
        if current != initial:
            with open(marker, 'a', encoding='utf-8') as out: out.write(json.dumps({'pid':pid,'before':initial,'after':current})+'\n')
            break
        time.sleep(.001)
    raise SystemExit(0)
text = open(sys.argv[1], encoding='utf-8').read()
home = sys.argv[2]
controller_socket = re.search(r'^external-controller-unix:\s*(\S+)', text, re.M).group(1).strip('"\'')
secret = re.search(r'^secret:\s*(\S+)', text, re.M).group(1)
port = int(re.search(r'^mixed-port:\s*(\d+)', text, re.M).group(1))
paths = [v.strip().strip('"\'') for v in re.findall(r'^\s*path:\s*(.+?)\s*$', text, re.M)]
paths = [p for p in paths if os.path.isabs(p)]
initial = {p: hashlib.sha256(open(p,'rb').read()).hexdigest() for p in paths if os.path.isfile(p)}
record = {os.path.basename(p):v for p,v in initial.items()}
record['binary'] = sys.argv[5]
record['path'] = os.environ.get('PATH', '<unset>')
with open(sys.argv[3], 'a', encoding='utf-8') as out: out.write(json.dumps(record)+'\n')
subprocess.Popen([sys.executable, __file__, '--watch', str(os.getpid()), json.dumps(paths), json.dumps(initial), sys.argv[4]], start_new_session=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
class ProxyHandler(socketserver.BaseRequestHandler):
    def handle(self): self.request.close()
socketserver.ThreadingTCPServer.allow_reuse_address = True
proxy = socketserver.ThreadingTCPServer(('127.0.0.1', port), ProxyHandler)
threading.Thread(target=proxy.serve_forever, daemon=True).start()
selected = ['node-a']
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.headers.get('Authorization') != 'Bearer ' + secret:
            self.send_error(401); return
        if self.path.startswith('/proxies/node-a/delay') or self.path.startswith('/proxies/node-b/delay'):
            self.send_response(200); self.end_headers(); self.wfile.write(b'{"delay":180}'); return
        if self.path.startswith('/proxies'):
            payload = {'proxies': {'select-main': {'name':'select-main','type':'Selector','all':['node-a','node-b'],'now':selected[0]}, 'node-a':{'name':'node-a','type':'Direct'}, 'node-b':{'name':'node-b','type':'Direct'}}}
            self.send_response(200); self.end_headers(); self.wfile.write(json.dumps(payload).encode()); return
        if self.path == '/configs':
            off = os.environ.get('CLASHPULSE_FAKE_TUN_OFF', '')
            enabled = bool(re.search(r'^\s+device:\s*clashpulse0\s*$', text, re.M)) and not (off and os.path.exists(off))
            self.send_response(200); self.end_headers(); self.wfile.write(json.dumps({'tun': {'enable': enabled}}).encode()); return
        self.send_error(404)
    def do_PUT(self):
        if self.headers.get('Authorization') != 'Bearer ' + secret:
            self.send_error(401); return
        if self.path == '/proxies/select-main':
            selected[0] = json.loads(self.rfile.read(int(self.headers.get('Content-Length','0'))))['name']
            self.send_response(204); self.end_headers(); return
        self.send_error(404)
    def do_PATCH(self):
        if self.headers.get('Authorization') != 'Bearer ' + secret:
            self.send_error(401); return
        if self.path == '/configs':
            body = json.loads(self.rfile.read(int(self.headers.get('Content-Length','0'))))
            modes = os.environ.get('CLASHPULSE_FAKE_MODES', '')
            if modes:
                with open(modes, 'a', encoding='utf-8') as out: out.write(body.get('mode', '') + '\n')
            fail = os.environ.get('CLASHPULSE_FAKE_PATCH_FAIL', '')
            if fail and os.path.exists(fail):
                self.send_error(500); return
            self.send_response(204); self.end_headers(); return
        self.send_error(404)
    def log_message(self, *args): pass
class UnixHTTPServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    def get_request(self):
        request, _ = super().get_request()
        return request, ('mihomo', 0)
UnixHTTPServer(controller_socket, Handler).serve_forever()
`
	if err := os.WriteFile(server, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "mihomo")
	// CLASHPULSE_FAKE_VALIDATE_BLOCK holds candidate validation (not the
	// inspection check) by this exact binary, not a privileged copy of it,
	// while the named file exists.
	const block = "block=\"$CLASHPULSE_FAKE_VALIDATE_BLOCK\"; if [ -n \"$block\" ] && [ -f \"$block\" ] && [ \"$4\" = -d ] && [ \"$0\" = %q ]; then : > \"$block.entered\"; while [ -f \"$block\" ]; do sleep 0.05; done; fi; "
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\n -v) echo 'Mihomo Meta v1.19.31 linux amd64'; exit 0;;\n -t) "+block+"if [ -f %q ] && [ \"$5\" = %q ]; then /bin/rm -f %q; exit 1; fi; exit 0;;\n -f) if [ -f %q ]; then /bin/rm -f %q; exit 0; fi; exec %q %q \"$2\" \"$4\" %q %q \"$0\" 2>>%q;;\nesac\nexit 1\n", binary, failValidation, filepath.Join(root, "state", "resources"), failValidation, failStart, failStart, python, server, startLog, mutationLog, fakeLog)
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return binary
}

func replaceStaticFile(path string, body []byte) error {
	temp := path + ".recovery"
	if err := os.WriteFile(temp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func writeJSONFile(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readJSONFile(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value map[string]string
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func equalJSONMap(a, b map[string]string) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

func readStartRecords(t *testing.T, path string) []map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []map[string]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestProxyModeSwitchesLiveWithoutRestart(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	starts := len(readStartRecords(t, h.startLog))
	global := core.ProxyModeGlobal
	if err := h.service.patchSettings(h.ctx, &ipc.ConfigPatch{ProxyMode: &global}); err != nil {
		t.Fatal(err)
	}
	if got := len(readStartRecords(t, h.startLog)); got != starts {
		t.Fatalf("mode switch restarted Mihomo: %d starts, want %d", got, starts)
	}
	onDisk, err := os.ReadFile(h.service.configPath())
	if err != nil {
		t.Fatal(err)
	}
	for name, generated := range map[string][]byte{"running": h.service.generated, "on disk": onDisk} {
		if !bytes.Contains(generated, []byte("mode: global")) {
			t.Fatalf("%s generated config lacks the new mode", name)
		}
	}
	if got := h.service.stateSnapshot().ProxyMode; got != core.ProxyModeGlobal {
		t.Fatalf("snapshot proxy mode = %q", got)
	}
}

func TestProxyModeFallbacksKeepRunningModeConsistent(t *testing.T) {
	root := localtest.Dir(t)
	modes, patchFail := filepath.Join(root, "modes"), filepath.Join(root, "patch-fail")
	t.Setenv("CLASHPULSE_FAKE_MODES", modes)
	t.Setenv("CLASHPULSE_FAKE_PATCH_FAIL", patchFail)
	h := newStaticRuntime(t)
	h.activate(t)

	// A rejected live switch still lands the mode, through a restart.
	if err := os.WriteFile(patchFail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	starts := len(readStartRecords(t, h.startLog))
	global := core.ProxyModeGlobal
	if err := h.service.patchSettings(h.ctx, &ipc.ConfigPatch{ProxyMode: &global}); err != nil {
		t.Fatal(err)
	}
	if got := len(readStartRecords(t, h.startLog)); got != starts+1 || !bytes.Contains(h.service.generated, []byte("mode: global")) {
		t.Fatalf("failed live switch: %d starts (want %d), running config has global = %t", got, starts+1, bytes.Contains(h.service.generated, []byte("mode: global")))
	}
	if err := os.Remove(patchFail); err != nil {
		t.Fatal(err)
	}

	// A live switch whose config write fails is switched back, so the running
	// mode never disagrees with the generated file.
	// Renaming a file onto a non-empty directory fails, so the write does too.
	generated := h.service.configPath()
	before := bytes.Clone(h.service.generated)
	if err := os.Remove(generated); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(generated, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}
	direct := core.ProxyModeDirect
	if err := h.service.patchSettings(h.ctx, &ipc.ConfigPatch{ProxyMode: &direct}); err == nil {
		t.Fatal("mode change succeeded although the generated config could not be written")
	}
	if err := os.RemoveAll(generated); err != nil {
		t.Fatal(err)
	}
	sent, err := os.ReadFile(modes)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Fields(string(sent)); len(lines) < 2 || lines[len(lines)-2] != core.ProxyModeDirect || lines[len(lines)-1] != core.ProxyModeGlobal {
		t.Fatalf("live modes sent = %q, want direct then the revert to global", lines)
	}
	if !bytes.Equal(h.service.generated, before) {
		t.Fatal("running config changed although the write failed")
	}
}

func TestMihomoDebugLogIsOptIn(t *testing.T) {
	logPath := func(h *staticRuntime) string { return filepath.Join(h.stateDir, "mihomo.log") }
	off := newStaticRuntime(t)
	off.activate(t)
	if _, err := os.Stat(logPath(off)); !os.IsNotExist(err) {
		t.Fatalf("debug_log off created a log: %v", err)
	}

	on := newStaticRuntime(t)
	snapshot := on.service.store.Snapshot()
	snapshot.Mihomo.DebugLog = true
	on.service.store.Replace(snapshot)
	on.activate(t)
	info, err := os.Stat(logPath(on))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("debug log = %v, %v", info, err)
	}
}

func TestMihomoDebugLogToggleRestartsRunningMihomo(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	logPath := filepath.Join(h.stateDir, "mihomo.log")
	configPath := filepath.Join(h.configDir, "config.toml")
	base, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	reload := func(extra string) {
		t.Helper()
		body := strings.Replace(string(base), "[mihomo]\n", "[mihomo]\n"+extra, 1)
		if err := config.Write(configPath, []byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandReloadConfiguration}); err != nil {
			t.Fatal(err)
		}
	}
	startsBefore := len(readStartRecords(t, h.startLog))
	reload("debug_log = true\n")
	if got := len(readStartRecords(t, h.startLog)); got != startsBefore+1 {
		t.Fatalf("enabling debug_log: starts = %d, want %d", got, startsBefore+1)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("enabling debug_log left no log: %v", err)
	}
}
