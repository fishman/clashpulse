package ui

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/monitor"
)

func TestURLTestGroupDoesNotOfferManagedActions(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	var sent []ipc.Command
	page := newProxyPage(func(command ipc.Command) { sent = append(sent, command) })
	page.update(core.Snapshot{Groups: []core.GroupSnapshot{{ID: "url-test", Type: "URLTest", Selected: "alpha", Proxies: []string{"alpha", "beta"}}}})
	if !page.automation.Disabled() || !page.probe.Disabled() {
		t.Fatal("managed-group controls remain enabled for URLTest")
	}
	page.list.OnSelected(1)
	page.automation.OnChanged(true)
	page.probe.OnTapped()
	if len(sent) != 0 {
		t.Fatalf("URLTest generated unsupported intent: %+v", sent)
	}
}

func TestManagedProxyGroupSelectionSendsIntent(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	var sent []ipc.Command
	page := newProxyPage(func(command ipc.Command) { sent = append(sent, command) })
	page.update(core.Snapshot{
		Groups:  []core.GroupSnapshot{{ID: "managed", Label: "select-main", Type: "Selector", Selected: "alpha", Proxies: []string{"alpha", "beta"}}},
		Proxies: []core.ProxySnapshot{{GroupID: "managed", ID: "alpha", Label: "node-a"}, {GroupID: "managed", ID: "beta", Label: "node-b"}},
	})
	if page.groupSelect.Selected != "select-main (Selector)" || page.list.Hidden || page.probe.Disabled() {
		t.Fatal("active managed group did not expose proxy choices")
	}
	page.list.OnSelected(1)
	if len(sent) != 1 || sent[0].Kind != ipc.CommandSelectGroup || sent[0].GroupID != "managed" || sent[0].ChoiceID != "beta" {
		t.Fatalf("proxy row selection command = %+v", sent)
	}
}

func TestStreamProbeButtonFollowsRunningGroups(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	view := newDesktopUI(t.Context(), "", app.NewWindow("ClashPulse"))
	button := view.proxyPage.streamProbe
	if !button.Disabled() {
		t.Fatal("stream probe enabled before the service connected")
	}
	running := []core.GroupSnapshot{{ID: "main", Type: "Selector", Selected: "alpha", Proxies: []string{"alpha"}}}
	declared := []core.GroupSnapshot{{ID: "main", Type: "Selector", Proxies: []string{"alpha"}, NotRunning: true}}
	view.postSnapshot(core.Snapshot{Groups: declared})
	fyne.DoAndWait(func() {})
	if !button.Disabled() {
		t.Fatal("stream probe enabled while Mihomo is not running")
	}
	view.postSnapshot(core.Snapshot{Monitor: core.MonitorSnapshot{SwitchPolicy: monitor.SwitchLowestLatency}})
	fyne.DoAndWait(func() {})
	if !button.Disabled() {
		t.Fatal("stream probe enabled with no group")
	}
	for _, policy := range monitor.SwitchPolicies {
		view.postSnapshot(core.Snapshot{Monitor: core.MonitorSnapshot{SwitchPolicy: policy}, Groups: running})
		fyne.DoAndWait(func() {})
		if button.Disabled() {
			t.Fatalf("stream probe disabled under %s", policy)
		}
	}
	button.OnTapped()
	select {
	case command := <-view.actions:
		if command.Kind != ipc.CommandStreamProbe || command.GroupID != "" {
			t.Fatalf("stream probe sent %+v", command)
		}
	default:
		t.Fatal("stream probe sent nothing")
	}
	view.postDisconnected()
	fyne.DoAndWait(func() {})
	if !button.Disabled() {
		t.Fatal("stream probe enabled while disconnected")
	}
}

func TestShowRevisionRaisesTheWindow(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	view := newDesktopUI(t.Context(), "", app.NewWindow("ClashPulse"))
	raised := 0
	view.raise = func() { raised++ }
	for _, revision := range []uint64{4, 4, 5} {
		view.postSnapshot(core.Snapshot{ShowRevision: revision})
		fyne.DoAndWait(func() {})
	}
	// The first snapshot is a baseline; only the change to 5 raises.
	if raised != 1 {
		t.Fatalf("raised %d times, want 1", raised)
	}
}

func TestChoosingAGroupSendsFocusAndHonoursTheRememberedGroup(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	var sent []ipc.Command
	page := newProxyPage(func(c ipc.Command) { sent = append(sent, c) })
	groups := []core.GroupSnapshot{{ID: "g1", Label: "One", Type: "select"}, {ID: "g2", Label: "Two", Type: "select"}}
	// The remembered group opens first, ahead of the first in the list.
	page.update(core.Snapshot{Groups: groups, FocusedGroup: "g2"})
	if page.selectedGroupID != "g2" {
		t.Fatalf("opened on %q, want the remembered g2", page.selectedGroupID)
	}
	if len(sent) != 0 {
		t.Fatalf("restoring the remembered group sent %+v", sent)
	}
	page.groupSelect.SetSelected(groupLabel(groups[0]))
	if len(sent) != 1 || sent[0].Kind != ipc.CommandFocusGroup || sent[0].GroupID != "g1" {
		t.Fatalf("choosing a group sent %+v", sent)
	}
	// Later snapshots with the same remembered group do not undo the user's pick.
	page.update(core.Snapshot{Groups: groups, FocusedGroup: "g2"})
	if page.selectedGroupID != "g1" {
		t.Fatalf("a refresh moved the selection to %q", page.selectedGroupID)
	}
	// A new remembered group (another client chose it) does.
	page.update(core.Snapshot{Groups: groups, FocusedGroup: "g1"})
	page.update(core.Snapshot{Groups: groups, FocusedGroup: "g2"})
	if page.selectedGroupID != "g2" {
		t.Fatalf("remembered group change ignored: %q", page.selectedGroupID)
	}
}

// A slow echo of an earlier pick must not pull the page back from a later one.
func TestFocusEchoDoesNotUndoALaterGroupPick(t *testing.T) {
	app := test.NewApp()
	defer app.Quit()
	page := newProxyPage(func(ipc.Command) {})
	groups := []core.GroupSnapshot{{ID: "g1", Label: "One", Type: "select"}, {ID: "g2", Label: "Two", Type: "select"}, {ID: "g3", Label: "Three", Type: "select"}}
	page.update(core.Snapshot{Groups: groups, FocusedGroup: "g1"})
	page.groupSelect.SetSelected(groupLabel(groups[1]))
	page.groupSelect.SetSelected(groupLabel(groups[2]))
	for _, echo := range []string{"g2", "g3"} {
		page.update(core.Snapshot{Groups: groups, FocusedGroup: echo})
		if page.selectedGroupID != "g3" {
			t.Fatalf("echo of %s moved the page to %s", echo, page.selectedGroupID)
		}
	}
}
