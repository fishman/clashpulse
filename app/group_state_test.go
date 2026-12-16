package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/mihomo"
)

func seedGroups(t *testing.T, h *staticRuntime, content string) {
	t.Helper()
	if err := os.MkdirAll(h.stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.stateDir, "groups.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readGroups(t *testing.T, h *staticRuntime) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(h.stateDir, "groups.json"))
	return strings.TrimSpace(string(data))
}

func restoreLines(h *staticRuntime) (lines []string) {
	for _, entry := range h.service.snapshot.Diagnostics {
		if entry.Kind == "restore_group" {
			lines = append(lines, entry.Message)
		}
	}
	return lines
}

func TestSelectStoresAutomationOffAndProxyPrivately(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	group := h.service.snapshot.Groups[0]
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: group.ID, ChoiceID: opaqueID("node-b")}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(h.stateDir, "groups.json"))
	if got := readGroups(t, h); got != `{"groups":{"select-main":{"automation":false,"selected":"node-b","node":"node-b"}}}` || err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("groups.json = %q, %v, %v", got, err, info)
	}
}

func TestAutomationChangesAreStoredPerGroupAndClearThePick(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	group := h.service.snapshot.Groups[0]
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: group.ID, ChoiceID: opaqueID("node-b")}); err != nil {
		t.Fatal(err)
	}
	if err := h.service.setGroupAutomation(group.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := readGroups(t, h); got != `{"groups":{"select-main":{"automation":true,"node":"node-b"}}}` {
		t.Fatalf("after automation on: %q", got)
	}
	if err := h.service.setGroupAutomation(group.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := readGroups(t, h); got != `{"groups":{"select-main":{"automation":false,"node":"node-b"}}}` {
		t.Fatalf("after automation off: %q", got)
	}
}

func TestNonSelectGroupsAreNeverStored(t *testing.T) {
	h := newStaticRuntime(t)
	h.service.storeAutomation(mihomo.Group{Name: "auto", Type: "url-test"}, true)
	h.service.storeGroup(mihomo.Group{Name: "fb", Type: "fallback"}, func(s *groupState) { s.Selected = "x" })
	if _, err := os.Stat(filepath.Join(h.stateDir, "groups.json")); !os.IsNotExist(err) {
		t.Fatalf("a non-select group was stored: %v", err)
	}
}

func TestFreshStartRestoresStoredAutomationAndSelection(t *testing.T) {
	h := newStaticRuntime(t)
	seedGroups(t, h, `{"groups":{"select-main":{"automation":false,"selected":"node-b"}}}`)
	h.activate(t)
	group := h.service.snapshot.Groups[0]
	if group.Selected != opaqueID("node-b") || group.AutomationEnabled || !h.service.manualOverride[group.ID] || len(restoreLines(h)) != 0 {
		t.Fatalf("group = %+v, lines %v", group, restoreLines(h))
	}
}

func TestFreshStartRestoresStoredAutomationOn(t *testing.T) {
	h := newStaticRuntime(t)
	seedGroups(t, h, `{"groups":{"select-main":{"automation":true}}}`)
	h.activate(t)
	if !h.service.automation[opaqueID("select-main")] {
		t.Fatal("stored automation flag not restored")
	}
}

func TestStoredGroupOrProxyThatIsGoneIsSkippedWithOneLineEach(t *testing.T) {
	h := newStaticRuntime(t)
	seedGroups(t, h, `{"groups":{"gone-group":{"automation":true,"selected":"node-b"},"select-main":{"automation":false,"selected":"vanished"}}}`)
	h.activate(t)
	if got := h.service.snapshot.Groups[0].Selected; got != opaqueID("node-a") {
		t.Fatalf("selected = %q, want the default", got)
	}
	lines := restoreLines(h)
	if len(lines) != 2 {
		t.Fatalf("lines = %v, want one per skipped entry", lines)
	}
	for _, line := range lines {
		for _, name := range []string{"gone-group", "vanished", "select-main"} {
			if strings.Contains(line, name) {
				t.Fatalf("line names %q: %q", name, line)
			}
		}
	}
}

func TestCorruptGroupsFileIsIgnored(t *testing.T) {
	h := newStaticRuntime(t)
	seedGroups(t, h, `{not json`)
	h.activate(t)
	if lines := restoreLines(h); len(lines) != 1 {
		t.Fatalf("lines = %v, want one", lines)
	}
}

func TestAutoFastestStoresAutomationOfSelectGroups(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSetAutoFastest, Automation: &ipc.AutomationSetting{Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	if got := readGroups(t, h); got != `{"groups":{"select-main":{"automation":true}}}` {
		t.Fatalf("groups.json = %q", got)
	}
}

func TestFocusedGroupIsStoredAndRestoredOnStart(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	group := h.service.snapshot.Groups[0]
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: group.ID}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readGroups(t, h), `"last":"select-main"`) || h.service.snapshot.FocusedGroup != group.ID {
		t.Fatalf("groups.json = %q, focused %q", readGroups(t, h), h.service.snapshot.FocusedGroup)
	}
	fresh := newStaticRuntime(t)
	seedGroups(t, fresh, `{"last":"select-main","groups":{}}`)
	fresh.activate(t)
	if got := fresh.service.snapshot.FocusedGroup; got != opaqueID("select-main") {
		t.Fatalf("focused group after a fresh start = %q", got)
	}
}

// Choosing a group applies its stored automation at once, with no node pressed.
func TestFocusingAGroupAppliesItsStoredAutomation(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	group := h.service.snapshot.Groups[0]
	if h.service.automation[group.ID] {
		t.Fatal("setup: automation already on")
	}
	seedGroups(t, h, `{"groups":{"select-main":{"automation":true}}}`)
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: group.ID}); err != nil {
		t.Fatal(err)
	}
	if !h.service.automation[group.ID] || !slices.Contains(h.service.store.Snapshot().Monitor.AutomatedGroups, group.ID) {
		t.Fatal("stored automation did not take effect on focus")
	}
}

func TestFocusIgnoresUnknownGroups(t *testing.T) {
	h := newStaticRuntime(t)
	h.activate(t)
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("nope")}); err != nil {
		t.Fatal(err)
	}
	if h.service.snapshot.FocusedGroup != "" {
		t.Fatal("focused an unknown group")
	}
}
