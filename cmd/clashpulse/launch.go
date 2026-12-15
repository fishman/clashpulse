package main

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/fishman/clashpulse/app"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/tui"
)

// launchEnv is what a bare `clashpulse` launch consults and may start.
type launchEnv struct {
	terminal                      bool
	windowRunning, serviceRunning func() bool
	show, tui, hostTUI, gui       func(context.Context) error
}

// launch picks what a bare launch does: reuse a running instance, else a TUI
// on a terminal, else the GUI.
func launch(ctx context.Context, e launchEnv) error {
	switch {
	case e.windowRunning():
		return e.show(ctx)
	case e.serviceRunning():
		if e.terminal {
			return e.tui(ctx)
		}
		return errors.New("clashpulse: a daemon is running; run clashpulse tui in a terminal")
	case e.terminal:
		return e.hostTUI(ctx)
	}
	return e.gui(ctx)
}

func newLaunchEnv() launchEnv {
	endpoint := ipc.DefaultEndpoint()
	return launchEnv{
		terminal:       isTerminal(os.Stdin) && isTerminal(os.Stdout),
		windowRunning:  windowRunning,
		serviceRunning: func() bool { return serviceRunning(context.Background(), endpoint) },
		show:           func(ctx context.Context) error { return sendShow(ctx, endpoint) },
		tui:            func(ctx context.Context) error { return tui.Run(ctx, "") },
		hostTUI:        func(ctx context.Context) error { return hostService(ctx, app.Run, endpoint, tui.Run) },
		gui:            func(ctx context.Context) error { return runDesktop(ctx, app.Run) },
	}
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func windowRunning() bool {
	release, err := app.AcquireWindowLock()
	if err != nil {
		return errors.Is(err, app.ErrWindowRunning)
	}
	release()
	return false
}

// sendShow asks the running window to come forward.
func sendShow(ctx context.Context, endpoint string) error {
	dial, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	client, err := ipc.Dial(dial, endpoint)
	if err != nil {
		return err
	}
	defer client.Close()
	_, err = client.Send(dial, ipc.Command{Kind: ipc.CommandShow})
	return err
}
