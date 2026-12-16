package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/fishman/clashpulse/core"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/fishman/clashpulse/app"
	"github.com/fishman/clashpulse/ipc"
	"github.com/fishman/clashpulse/tui"
	"github.com/fishman/clashpulse/ui"
)

// version is set by release builds with -ldflags "-X 'main.version=clashpulse vX.Y.Z'".
var version = "clashpulse dev"

func main() {
	app.Version = version
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	actions := cliActions{
		run: app.Run, desktop: runDesktop, tui: func(ctx context.Context) error { return tui.Run(ctx, "") },
		activateFile: app.RunFile, mihomoCommand: app.MihomoCommand,
		launch: func(ctx context.Context) error { return launch(ctx, newLaunchEnv()) },
		refresh: func(ctx context.Context, kind, id string, show bool) error {
			if handled, err := serviceRefresh(ctx, ipc.DefaultEndpoint(), kind, id, show); handled {
				return err
			}
			return app.RefreshWithOptions(ctx, kind, id, app.RefreshOptions{ShowResponse: show})
		},
		// A running service validates what it downloads, so download through it
		// is a full refresh; it still never activates.
		download: func(ctx context.Context, id string, show bool) error {
			if handled, err := serviceRefresh(ctx, ipc.DefaultEndpoint(), core.KindSubscription, id, show); handled {
				return err
			}
			return app.DownloadWithOptions(ctx, id, app.RefreshOptions{ShowResponse: show})
		},
	}
	os.Exit(runCLI(ctx, os.Args, os.Stdout, os.Stderr, actions))
}

func runDesktop(ctx context.Context, runner func(context.Context) error) error {
	endpoint := ipc.DefaultEndpoint()
	// One window per user: a second launch shows the running window instead.
	release, err := app.AcquireWindowLock()
	if errors.Is(err, app.ErrWindowRunning) {
		return sendShow(ctx, endpoint)
	}
	if err != nil {
		return err
	}
	defer release()
	return hostService(ctx, runner, endpoint, ui.Run)
}

// hostService runs client against the service on endpoint, starting the
// service in this process when none is running. One lifecycle owner exists per
// machine: a running owner holds the state, ports, and System Proxy, so a
// launch without one hosts it and stops it again on exit.
func hostService(ctx context.Context, runner func(context.Context) error, endpoint string, client func(context.Context, string) error) error {
	if serviceRunning(ctx, endpoint) {
		return client(ctx, endpoint)
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runner(serviceCtx) }()
	readyCtx, stop := context.WithTimeout(serviceCtx, 5*time.Second)
	defer stop()
	for {
		attempt, closeAttempt := context.WithTimeout(readyCtx, 150*time.Millisecond)
		dialed, err := ipc.Dial(attempt, endpoint)
		closeAttempt()
		if err == nil {
			dialed.Close()
			break
		}
		select {
		case err := <-done:
			return err
		case <-readyCtx.Done():
			return fmt.Errorf("clashpulse: desktop service did not become ready: %w", readyCtx.Err())
		case <-time.After(30 * time.Millisecond):
		}
	}
	viewErr := client(serviceCtx, endpoint)
	cancel()
	serviceErr := <-done
	if viewErr != nil {
		return viewErr
	}
	return serviceErr
}

// serviceRunning reports whether a lifecycle owner already serves the endpoint.
// A refused connection is the only answer that lets this process become the
// owner itself, so an unreadable endpoint is reported as not running.
func serviceRunning(ctx context.Context, endpoint string) bool {
	probe, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	client, err := ipc.Dial(probe, endpoint)
	if err != nil {
		return false
	}
	client.Close()
	return true
}
