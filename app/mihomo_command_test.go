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

func commandDirs(t *testing.T) (configDir, stateDir string) {
	t.Helper()
	root := localtest.Dir(t)
	configDir, stateDir = filepath.Join(root, "cfg"), filepath.Join(root, "state")
	for _, dir := range []string{configDir, stateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return configDir, stateDir
}

// commandSetup activates a subscription whose profile holds credentials, then
// leaves no generated.yaml. The fake
// binary logs every call except inspection (-v, -t).
func commandSetup(t *testing.T) (configDir, stateDir, calls string) {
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
	return configDir, stateDir, calls
}

func TestMihomoCommandRendersOneWayWithoutStartingMihomo(t *testing.T) {
	configDir, stateDir, calls := commandSetup(t)
	rendered := filepath.Join(stateDir, "mihomo-command.yaml")
	got, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(rendered)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("rendered file: %v %v", info, err)
	}
	if !strings.Contains(got, " -f '"+rendered+"' ") {
		t.Fatalf("command does not use rendered file: %s", got)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("mihomo was run")
	}
	for _, secret := range []string{"password", "uuid", "hunter2", "token-abc", "127.0.0.1:"} {
		if strings.Contains(got, secret) {
			t.Fatalf("output leaks %q: %s", secret, got)
		}
	}
	// A live generated.yaml changes nothing: the command never reads it.
	if err := os.WriteFile(filepath.Join(stateDir, "generated.yaml"), []byte("log-level: info\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	again, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err != nil || again != got {
		t.Fatalf("output differs with generated.yaml present: %v\n%s\n%s", err, got, again)
	}
	if data, _ := os.ReadFile(rendered); bytes.Equal(data, []byte("log-level: info\n")) {
		t.Fatal("rendered file is the live config")
	}
	// Verbose copies the render with log-level debug; the render itself never
	// carries it, so it stays what mihomo-command rendered.
	got, err = MihomoCommandAt(t.Context(), configDir, stateDir, true)
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := os.ReadFile(rendered)
	debug, _ := os.ReadFile(filepath.Join(stateDir, "mihomo-run-debug.yaml"))
	if bytes.Contains(plain, []byte("log-level: debug")) || !bytes.Contains(debug, []byte("log-level: debug")) || !strings.Contains(got, "mihomo-run-debug.yaml") {
		t.Fatalf("debug copy wrong: %s", got)
	}
}

func TestMihomoCommandWithoutActiveProfile(t *testing.T) {
	configDir, stateDir := commandDirs(t)
	_, err := MihomoCommandAt(t.Context(), configDir, stateDir, false)
	if err == nil || !strings.Contains(err.Error(), "no active subscription") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "mihomo-command.yaml")); !os.IsNotExist(err) {
		t.Fatal("file written without a profile")
	}
}
