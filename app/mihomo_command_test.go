package app

import (
	"bytes"
	"context"
	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/internal/localtest"
	"github.com/fishman/clashpulse/subscriptions"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const commandFixture = "log-level: info\nmixed-port: 7890\nexternal-controller: 127.0.0.1:9090\nsecret: example-secret\n" +
	"proxies:\n  - name: node\n    type: trojan\n    server: node.example.com\n    password: hunter2\n    uuid: 00000000-0000-0000-0000-000000000000\n"

func commandDirs(t *testing.T) (configDir, stateDir, binary string) {
	t.Helper()
	root := t.TempDir()
	configDir, stateDir = filepath.Join(root, "cfg dir"), filepath.Join(root, "state's dir")
	for _, dir := range []string{configDir, stateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	binary = filepath.Join(root, "mihomo")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte("[mihomo]\nbinary = \""+binary+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return configDir, stateDir, binary
}

func TestMihomoCommandPrintsQuotedRunLine(t *testing.T) {
	configDir, stateDir, binary := commandDirs(t)
	if err := os.WriteFile(filepath.Join(stateDir, "generated.yaml"), []byte(commandFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	want := q(binary) + " -d " + q(filepath.Join(stateDir, "resources")) + " -f " + q(filepath.Join(stateDir, "generated.yaml")) +
		" 2>&1 | tee " + q(filepath.Join(stateDir, "mihomo-run.log"))
	if !strings.Contains(got, "\n"+want+"\n") {
		t.Fatalf("output lacks command line\nwant %s\ngot  %s", want, got)
	}
	if !strings.Contains(got, "mixed-port") || !strings.Contains(got, "external-controller") {
		t.Fatalf("output lacks port collision warning: %s", got)
	}
}

func TestMihomoCommandVerboseUsesPrivateDebugCopy(t *testing.T) {
	configDir, stateDir, _ := commandDirs(t)
	live := filepath.Join(stateDir, "generated.yaml")
	if err := os.WriteFile(live, []byte(commandFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := MihomoCommandAt(t.Context(), configDir, stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(live)
	if string(after) != commandFixture {
		t.Fatal("live generated config was modified")
	}
	copyPath := filepath.Join(stateDir, "mihomo-run-debug.yaml")
	info, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("debug copy mode = %v", info.Mode().Perm())
	}
	data, _ := os.ReadFile(copyPath)
	if !bytes.Contains(data, []byte("log-level: debug")) || bytes.Contains(data, []byte("log-level: info")) || !bytes.Contains(data, []byte("mixed-port: 7890")) {
		t.Fatalf("debug copy wrong:\n%s", data)
	}
	if !strings.Contains(got, "mihomo-run-debug.yaml") || strings.Contains(got, " generated.yaml") {
		t.Fatalf("command does not use debug copy: %s", got)
	}
}

func TestMihomoCommandMissingGeneratedConfig(t *testing.T) {
	configDir, stateDir, _ := commandDirs(t)
	_, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err == nil || !strings.Contains(err.Error(), "no active subscription") {
		t.Fatalf("err = %v", err)
	}
}

func TestMihomoCommandOutputHasNoSecrets(t *testing.T) {
	configDir, stateDir, _ := commandDirs(t)
	if err := os.WriteFile(filepath.Join(stateDir, "generated.yaml"), []byte(commandFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "subscriptions.toml"), []byte("[[subscription]]\nid = \"sub\"\nname = \"Sub\"\nurl = \"https://sub.example.com/token-abc\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, verbose := range []bool{false, true} {
		got, err := MihomoCommandAt(t.Context(), configDir, stateDir, verbose)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"password", "uuid", "hunter2", "example-secret", "sub.example.com", "token-abc"} {
			if strings.Contains(got, secret) {
				t.Fatalf("output leaks %q: %s", secret, got)
			}
		}
	}
}

// offlineSetup activates a subscription whose profile holds credentials, then
// removes generated.yaml so the command must render on its own. The fake
// binary logs every call except inspection (-v, -t).
func offlineSetup(t *testing.T) (configDir, stateDir, calls string) {
	t.Helper()
	root := localtest.Dir(t)
	configDir, stateDir, calls = filepath.Join(root, "cfg"), filepath.Join(root, "state"), filepath.Join(root, "calls")
	if err := os.Mkdir(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "mihomo")
	script := "#!/bin/sh\ncase \"$1\" in -v) echo 'Mihomo Meta v1.19.30';; -t) ;; *) echo \"$@\" >> " + calls + ";; esac\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("proxies:\n  - name: node\n    type: trojan\n    server: node.example.com\n    port: 443\n    password: hunter2\n    uuid: 00000000-0000-0000-0000-000000000000\n"))
	}))
	t.Cleanup(server.Close)
	files := map[string]string{
		"resources.toml": "", "filters.toml": "",
		"config.toml":        "[mihomo]\nbinary = \"" + binary + "\"\n[monitor]\nenabled = false\n",
		"subscriptions.toml": "[[subscription]]\nid = \"daily\"\nurl = \"" + server.URL + "/token-abc\"\nenabled = true\nallow_http = true\ntimeout = \"2s\"\nroute = \"direct\"\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(configDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	initial, err := config.Load(configDir)
	if err != nil {
		t.Fatal(err)
	}
	service, err := newRuntimeService(configDir, stateDir, initial)
	if err != nil {
		t.Fatal(err)
	}
	// Activation without the lifecycle: record the profile, start nothing.
	store, err := subscriptions.NewStore(filepath.Join(stateDir, "subscriptions"))
	if err != nil {
		t.Fatal(err)
	}
	service.subs, err = subscriptions.NewService(store, subscriptions.Options{
		Transport: service.transport, Render: service.renderProfile, Validate: service.validateGenerated,
		Apply: func(context.Context, []byte) error { return nil }, Restore: func(context.Context, []byte) error { return nil }, Finalize: func() error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.subs.RefreshWith(t.Context(), initial.Subscriptions[0]); err != nil {
		t.Fatal(err)
	}
	if err := service.subs.Activate(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(stateDir, "generated.yaml"))
	return configDir, stateDir, calls
}

func TestMihomoCommandRendersOfflineWithoutRunningMihomo(t *testing.T) {
	configDir, stateDir, calls := offlineSetup(t)
	got, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	offline := filepath.Join(stateDir, "mihomo-offline.yaml")
	info, err := os.Stat(offline)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("offline file: %v %v", info, err)
	}
	if !strings.Contains(got, " -f '"+offline+"' ") {
		t.Fatalf("command does not use offline file: %s", got)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "generated.yaml")); !os.IsNotExist(err) {
		t.Fatal("generated.yaml was written")
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("mihomo was run")
	}
	for _, secret := range []string{"password", "uuid", "hunter2", "token-abc", "127.0.0.1:"} {
		if strings.Contains(got, secret) {
			t.Fatalf("output leaks %q: %s", secret, got)
		}
	}
	// Verbose re-renders (fresh secret each run), then copies: the rendered
	// file never carries the debug level, the copy does.
	got, err = MihomoCommandAt(t.Context(), configDir, stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	rendered, _ := os.ReadFile(offline)
	debug, _ := os.ReadFile(filepath.Join(stateDir, "mihomo-run-debug.yaml"))
	if bytes.Contains(rendered, []byte("log-level: debug")) || !bytes.Contains(debug, []byte("log-level: debug")) || !strings.Contains(got, "mihomo-run-debug.yaml") {
		t.Fatalf("debug copy wrong: %s", got)
	}
}

func TestMihomoCommandOfflineWithoutActiveProfile(t *testing.T) {
	configDir, stateDir, _ := commandDirs(t)
	_, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err == nil || !strings.Contains(err.Error(), "no active subscription") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "mihomo-offline.yaml")); !os.IsNotExist(err) {
		t.Fatal("offline file written without a profile")
	}
}
