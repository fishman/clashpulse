package app

import (
	"testing"

	"github.com/fishman/clashpulse/ipc"
)

func TestDeclaredGroupsFollowRunningState(t *testing.T) {
	h := newStaticRuntime(t)
	// No active profile: empty, no panic.
	h.service.showDeclared(h.ctx)
	if len(h.service.snapshot.Groups) != 0 || len(h.service.snapshot.Proxies) != 0 {
		t.Fatalf("groups without a profile: %+v", h.service.snapshot.Groups)
	}
	h.activate(t)
	running := h.service.snapshot.Groups
	if len(running) != 1 || running[0].NotRunning || running[0].Selected != opaqueID("node-a") {
		t.Fatalf("running groups = %+v", running)
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: running[0].ID, ChoiceID: opaqueID("node-b")}); err != nil {
		t.Fatalf("select while running: %v", err)
	}
	if err := h.service.stop(h.ctx); err != nil {
		t.Fatal(err)
	}
	groups, proxies := h.service.snapshot.Groups, h.service.snapshot.Proxies
	if len(groups) != 1 || !groups[0].NotRunning || groups[0].Type != "select" || groups[0].Selected != "" || len(groups[0].Proxies) != 2 || len(proxies) != 2 {
		t.Fatalf("stopped groups = %+v proxies = %+v", groups, proxies)
	}
	if groups[0].Proxies[0] != opaqueID("node-a") || groups[0].Proxies[1] != opaqueID("node-b") {
		t.Fatalf("declared order lost: %+v", groups[0].Proxies)
	}
	for _, proxy := range proxies {
		if proxy.LatencyMillis != 0 || proxy.MihomoMillis != 0 || proxy.Samples != 0 || proxy.Outcome != "" {
			t.Fatalf("declared proxy carries a measurement: %+v", proxy)
		}
	}
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: groups[0].ID, ChoiceID: opaqueID("node-b")}); err == nil {
		t.Fatal("select while stopped succeeded")
	}
	// Start again: controller data replaces the declared data.
	if err := h.service.execute(h.ctx, ipc.Command{Kind: ipc.CommandStart}); err != nil {
		t.Fatal(err)
	}
	if again := h.service.snapshot.Groups; len(again) != 1 || again[0].NotRunning || again[0].Selected == "" {
		t.Fatalf("restarted groups = %+v", again)
	}
}
