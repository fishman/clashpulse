package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/internal/localtest"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/mihomo"
)

// routeRuntime serves a select group "main" listing the url-test group "auto".
func routeRuntime(t *testing.T) (*runtimeService, func() string) {
	t.Helper()
	var mu sync.Mutex
	now := "n1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/main") {
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			now = body.Name
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"proxies":{` +
			`"main":{"name":"main","type":"Selector","all":["auto","n1","n2"],"now":"` + now + `"},` +
			`"auto":{"name":"auto","type":"URLTest","all":["n1","n2"],"now":"n1"},` +
			`"n1":{"name":"n1","type":"Direct"},"n2":{"name":"n2","type":"Direct"}}}`))
	}))
	t.Cleanup(server.Close)
	controller, err := mihomo.NewController(server.URL, "secret", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	configDir := t.TempDir()
	initial, err := config.Load(configDir)
	if err != nil {
		t.Fatal(err)
	}
	service, err := newRuntimeService(configDir, filepath.Join(configDir, "state"), initial)
	if err != nil {
		t.Fatal(err)
	}
	service.server, err = ipc.NewServer(ipc.ServerOptions{Endpoint: localtest.Endpoint(t), Handler: func(context.Context, ipc.Command) error { return nil }, InitialSnapshot: service.snapshot})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	service.controller, service.processCtx = controller, ctx
	if err := service.refreshGroups(ctx); err != nil {
		t.Fatal(err)
	}
	return service, func() string { mu.Lock(); defer mu.Unlock(); return now }
}

func TestChoosingAnAutoGroupRoutesMihomoThroughItAndBack(t *testing.T) {
	service, now := routeRuntime(t)
	ctx := context.Background()
	for _, g := range service.snapshot.Groups {
		if g.ID == opaqueID("main") && len(g.Proxies) != 2 {
			t.Fatalf("auto group listed as a node: %+v", g)
		}
	}
	// Pick a node by hand, then choose the auto group: Mihomo switches with no node press.
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandSelectGroup, GroupID: opaqueID("main"), ChoiceID: opaqueID("n2")}); err != nil {
		t.Fatal(err)
	}
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("auto")}); err != nil {
		t.Fatal(err)
	}
	if got := now(); got != "auto" {
		t.Fatalf("mihomo route = %q, want the auto group", got)
	}
	// Back to the main group: the last node comes back.
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("main")}); err != nil {
		t.Fatal(err)
	}
	if got := now(); got != "n2" {
		t.Fatalf("mihomo route = %q, want the last node n2", got)
	}
}

func TestReturningToAGroupWithoutAHistoryPicksItsFirstNode(t *testing.T) {
	service, now := routeRuntime(t)
	ctx := context.Background()
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("auto")}); err != nil {
		t.Fatal(err)
	}
	if got := now(); got != "auto" {
		t.Fatalf("route = %q", got)
	}
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("main")}); err != nil {
		t.Fatal(err)
	}
	if got := now(); got != "n1" {
		t.Fatalf("route = %q, want the first real node", got)
	}
}
