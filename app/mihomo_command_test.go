package app

import (
	"bytes"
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
	if err == nil || !strings.Contains(err.Error(), "has not started mihomo") {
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
