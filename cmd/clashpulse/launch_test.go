package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/fishman/clashpulse/internal/localtest"
	"github.com/fishman/clashpulse/ipc"
)

// fakeLaunch records which launch path ran.
type fakeLaunch struct {
	launchEnv
	calls []string
}

func newFakeLaunch(terminal, window, service bool) *fakeLaunch {
	f := &fakeLaunch{}
	note := func(name string) func(context.Context) error {
		return func(context.Context) error { f.calls = append(f.calls, name); return nil }
	}
	f.launchEnv = launchEnv{
		terminal: terminal, windowRunning: func() bool { return window }, serviceRunning: func() bool { return service },
		show: note("show"), tui: note("tui"), hostTUI: note("hostTUI"), gui: note("gui"),
	}
	return f
}

func TestLaunchAutoPick(t *testing.T) {
	for _, c := range []struct {
		name                     string
		terminal, window, daemon bool
		want, wantErr            string
	}{
		{"nothing running, terminal", true, false, false, "hostTUI", ""},
		{"nothing running, no terminal", false, false, false, "gui", ""},
		{"window running, terminal", true, true, true, "show", ""},
		{"window running, no terminal", false, true, true, "show", ""},
		{"daemon only, terminal", true, false, true, "tui", ""},
		{"daemon only, no terminal", false, false, true, "", "clashpulse: a daemon is running; run clashpulse tui in a terminal"},
	} {
		f := newFakeLaunch(c.terminal, c.window, c.daemon)
		err := launch(context.Background(), f.launchEnv)
		got := strings.Join(f.calls, ",")
		if got != c.want || (err == nil) != (c.wantErr == "") || err != nil && err.Error() != c.wantErr {
			t.Errorf("%s: calls=%q err=%v, want %q / %q", c.name, got, err, c.want, c.wantErr)
		}
	}
}

func TestCLIBareLaunchesAutoAndExplicitCommandsWin(t *testing.T) {
	var launches, guis, tuis, runs int
	actions := cliActions{
		launch:  func(context.Context) error { launches++; return nil },
		run:     func(context.Context) error { runs++; return nil },
		desktop: func(context.Context, func(context.Context) error) error { guis++; return nil },
		tui:     func(context.Context) error { tuis++; return nil },
	}
	for _, args := range [][]string{{"clashpulse"}, {"clashpulse", "gui"}, {"clashpulse", "tui"}, {"clashpulse", "daemon"}} {
		if code := runCLI(context.Background(), args, new(bytes.Buffer), new(bytes.Buffer), actions); code != 0 {
			t.Fatalf("%v exited %d", args, code)
		}
	}
	if launches != 1 || guis != 1 || tuis != 1 || runs != 1 {
		t.Fatalf("launch=%d gui=%d tui=%d daemon-run=%d", launches, guis, tuis, runs)
	}
}

func TestDaemonRunsServiceQuietlyAndStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	actions := cliActions{run: func(ctx context.Context) error { close(started); <-ctx.Done(); return nil }}
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runCLI(ctx, []string{"clashpulse", "daemon"}, &stdout, &stderr, actions) }()
	<-started
	cancel()
	select {
	case code := <-done:
		if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("daemon exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon ignored cancellation")
	}
}

func TestSendShowReachesTheService(t *testing.T) {
	endpoint := localtest.Endpoint(t)
	got := make(chan ipc.CommandKind, 1)
	server, err := ipc.NewServer(ipc.ServerOptions{Endpoint: endpoint, Handler: func(_ context.Context, c ipc.Command) error { got <- c.Kind; return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = server.Serve(ctx) }()
	t.Cleanup(func() { cancel(); _ = server.Close() })
	<-server.Ready()
	if err := sendShow(ctx, endpoint); err != nil {
		t.Fatal(err)
	}
	select {
	case kind := <-got:
		if kind != ipc.CommandShow {
			t.Fatalf("sent %q", kind)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("service never got the show command")
	}
}
