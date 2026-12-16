package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fishman/clashpulse/core"
	"github.com/fishman/notmutt/lib/xdg"
)

// Version names this build in the Mihomo debug log header; main sets it.
var Version = "clashpulse dev"

// appName names the per-user configuration and state directories.
const appName = "clashpulse"

// appDirs are this user's private configuration and state directories.
func appDirs() (configDir, stateDir string, err error) {
	configHome, stateHome := xdg.ConfigHome(), xdg.StateHome()
	if configHome == "" || stateHome == "" {
		return "", "", errors.New("clashpulse: cannot resolve private configuration and state directories")
	}
	return filepath.Join(configHome, appName), filepath.Join(stateHome, appName), nil
}

func Run(ctx context.Context) error {
	configDir, stateDir, err := appDirs()
	if err != nil {
		return err
	}
	return RunAt(ctx, configDir, stateDir, "")
}

func RunFile(ctx context.Context, path string, ready func() error) error {
	configDir, stateDir, err := appDirs()
	if err != nil {
		return core.WrapActivation(core.ActivationStateCommit, err)
	}
	return RunFileAt(ctx, configDir, stateDir, "", path, ready)
}

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("clashpulse: private state must be a real directory")
	}
	return os.Chmod(path, 0o700)
}
