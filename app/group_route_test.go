package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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
	service, now := routeRuntimeGroups(t)
	return service, func() string { return now("main") }
}

// routeRuntimeGroups also has "outer", a select listing "main" and "auto".
func routeRuntimeGroups(t *testing.T) (*runtimeService, func(group string) string) {
	t.Helper()
	var mu sync.Mutex
	current := map[string]string{"main": "n1", "outer": "n1"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			current[strings.TrimPrefix(r.URL.Path, "/proxies/")] = body.Name
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = w.Write([]byte(`{"proxies":{` +
			`"outer":{"name":"outer","type":"Selector","all":["main","auto","n1"],"now":"` + current["outer"] + `"},` +
			`"main":{"name":"main","type":"Selector","all":["auto","n1","n2"],"now":"` + current["main"] + `"},` +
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
	return service, func(group string) string { mu.Lock(); defer mu.Unlock(); return current[group] }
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

// Choosing a select group that another select lists tells Mihomo to use it.
func TestChoosingANestedSelectGroupRoutesTheParentThroughIt(t *testing.T) {
	service, now := routeRuntimeGroups(t)
	ctx := context.Background()
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("main")}); err != nil {
		t.Fatal(err)
	}
	if got := now("outer"); got != "main" {
		t.Fatalf("outer routes through %q, want main", got)
	}
	if err := service.execute(ctx, ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("auto")}); err != nil {
		t.Fatal(err)
	}
	if now("outer") != "auto" || now("main") != "auto" {
		t.Fatalf("outer=%q main=%q, want both through auto", now("outer"), now("main"))
	}
}

func TestAutoGroupNobodyListsIsReportedNotSilent(t *testing.T) {
	service, now := routeRuntime(t)
	// Drop "auto" from every select group's members, as a stale render would.
	for id, group := range service.groups {
		group.Proxies = slices.DeleteFunc(slices.Clone(group.Proxies), func(name string) bool { return name == "auto" })
		service.groups[id] = group
	}
	if err := service.execute(context.Background(), ipc.Command{Kind: ipc.CommandFocusGroup, GroupID: opaqueID("auto")}); err != nil {
		t.Fatal(err)
	}
	if now() == "auto" {
		t.Fatal("routed through a group nobody lists")
	}
	for _, entry := range service.snapshot.Diagnostics {
		if strings.Contains(entry.Message, "not listed by any select group") {
			return
		}
	}
	t.Fatalf("no diagnostic for the unroutable auto group: %+v", service.snapshot.Diagnostics)
}
