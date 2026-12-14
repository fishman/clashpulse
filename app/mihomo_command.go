package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/mihomo"
	"github.com/fishman/notmutt/lib/xdg"
	"gopkg.in/yaml.v3"
)

// MihomoCommand prints a foreground Mihomo run line for the active generated
// configuration. It starts nothing and never prints config contents.
func MihomoCommand(ctx context.Context, verbose bool) (string, error) {
	configHome, stateHome := xdg.ConfigHome(), xdg.StateHome()
	if configHome == "" || stateHome == "" {
		return "", fmt.Errorf("clashpulse: cannot resolve private configuration and state directories")
	}
	return MihomoCommandAt(ctx, filepath.Join(configHome, "clashpulse"), filepath.Join(stateHome, "clashpulse"), verbose)
}

func MihomoCommandAt(ctx context.Context, configDir, stateDir string, verbose bool) (string, error) {
	live := filepath.Join(stateDir, "generated.yaml")
	data, err := os.ReadFile(live)
	var binary string
	switch {
	case err == nil:
		if binary, err = configuredBinary(configDir, stateDir); err != nil {
			return "", err
		}
	case os.IsNotExist(err):
		if live, data, binary, err = renderOffline(ctx, configDir, stateDir); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("clashpulse: generated config unavailable")
	}
	if verbose {
		if live, err = writeDebugCopy(stateDir, data); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString("# Ports in the config (mixed-port, external-controller) collide with a running clashpulse mihomo; stop it first.\n")
	fmt.Fprintf(&b, "%s -d %s -f %s 2>&1 | tee %s\n", shellQuote(binary), shellQuote(filepath.Join(stateDir, "resources")), shellQuote(live), shellQuote(filepath.Join(stateDir, "mihomo-run.log")))
	return b.String(), nil
}

func configuredBinary(configDir, stateDir string) (string, error) {
	snapshot, err := config.Load(configDir)
	if err != nil {
		return "", fmt.Errorf("clashpulse: configuration is invalid")
	}
	selection := mihomo.Selection{Kind: "path", Path: snapshot.Mihomo.Binary}
	switch snapshot.Mihomo.Binary {
	case "system", "bundled":
		selection = mihomo.Selection{Kind: snapshot.Mihomo.Binary}
	}
	if selection.Kind == "bundled" {
		path, err := mihomo.InstallBundled(stateDir)
		if err != nil {
			return "", fmt.Errorf("clashpulse: %w", err)
		}
		selection.Path = path
	}
	binary, err := mihomo.Resolve(selection)
	if err != nil {
		return "", fmt.Errorf("clashpulse: %w", err)
	}
	return binary, nil
}

// renderOffline renders the active profile through the lifecycle's own render
// path into mihomo-offline.yaml. Managed resources must already be present: it
// never downloads, starts Mihomo, or touches the proxy; the binary is only
// inspected (-v, -t) so capability gating matches a real start.
func renderOffline(ctx context.Context, configDir, stateDir string) (path string, data []byte, binary string, err error) {
	s, intent, release, err := openOfflineRuntime(ctx, configDir, stateDir, RefreshOptions{})
	if err != nil {
		return "", nil, "", err
	}
	defer release()
	_, profile, err := s.subs.ActiveProfile()
	if err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: no generated config and no active subscription; activate a subscription or run clashpulse once")
	}
	capability, err := s.selectedCapability(ctx)
	if err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: %w", err)
	}
	home, paths, err := s.registry.PathsWithHome(intent)
	if err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: managed resources are unavailable (run clashpulse refresh): %w", err)
	}
	if data, err = s.renderWithHome(ctx, profile, intent, home, paths, capability); err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: render config: %w", err)
	}
	path = filepath.Join(stateDir, "mihomo-offline.yaml")
	if err := config.Write(path, data); err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: write offline config: %w", err)
	}
	return path, data, capability.Path, nil
}

// writeDebugCopy keeps the live config untouched; the copy is private state.
func writeDebugCopy(stateDir string, data []byte) (string, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("clashpulse: generated config is not a mapping")
	}
	root := document.Content[0]
	set := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "log-level" {
			root.Content[i+1].SetString("debug")
			set = true
		}
	}
	if !set {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "log-level"}, &yaml.Node{Kind: yaml.ScalarNode, Value: "debug"})
	}
	out, err := yaml.Marshal(&document)
	if err != nil {
		return "", fmt.Errorf("clashpulse: render debug config: %w", err)
	}
	path := filepath.Join(stateDir, "mihomo-run-debug.yaml")
	if err := config.Write(path, out); err != nil {
		return "", fmt.Errorf("clashpulse: write debug config: %w", err)
	}
	return path, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
