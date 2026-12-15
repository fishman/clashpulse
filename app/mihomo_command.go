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
func MihomoCommand(ctx context.Context, verbose, redact bool) (string, error) {
	configHome, stateHome := xdg.ConfigHome(), xdg.StateHome()
	if configHome == "" || stateHome == "" {
		return "", fmt.Errorf("clashpulse: cannot resolve private configuration and state directories")
	}
	return MihomoCommandAt(ctx, filepath.Join(configHome, "clashpulse"), filepath.Join(stateHome, "clashpulse"), verbose, redact)
}

func MihomoCommandAt(ctx context.Context, configDir, stateDir string, verbose, redact bool) (string, error) {
	live, data, binary, err := renderCommandConfig(ctx, configDir, stateDir)
	if err != nil {
		return "", err
	}
	if redact {
		if verbose {
			return "", fmt.Errorf("clashpulse: --redact and --verbose cannot be combined")
		}
		return writeRedactedCopy(stateDir, data)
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

// renderCommandConfig renders the active profile through the lifecycle's own
// render path into mihomo-command.yaml. Managed resources must already be
// present: it never downloads, starts Mihomo, or touches the proxy; the binary
// is only inspected (-v, -t) so capability gating matches a real start.
func renderCommandConfig(ctx context.Context, configDir, stateDir string) (path string, data []byte, binary string, err error) {
	s, _, release, err := openOfflineRuntime(ctx, configDir, stateDir, RefreshOptions{})
	if err != nil {
		return "", nil, "", err
	}
	defer release()
	data, _, capability, err := s.renderActive(ctx, mihomo.Capability{})
	if err != nil {
		return "", nil, "", err
	}
	path = filepath.Join(stateDir, "mihomo-command.yaml")
	if err := config.Write(path, data); err != nil {
		return "", nil, "", fmt.Errorf("clashpulse: write rendered config: %w", err)
	}
	return path, data, capability.Path, nil
}

// renderActive renders the active profile with the current settings through
// the lifecycle's render path. It never downloads or starts anything. A known
// capability skips binary inspection.
func (s *runtimeService) renderActive(ctx context.Context, known mihomo.Capability) ([]byte, []mihomo.Group, mihomo.Capability, error) {
	profile, err := s.profileForRuntime()
	if err != nil {
		return nil, nil, mihomo.Capability{}, fmt.Errorf("clashpulse: no active subscription; activate one first")
	}
	capability := known
	if capability.Path == "" {
		if capability, err = s.selectedCapability(ctx); err != nil {
			return nil, nil, capability, fmt.Errorf("clashpulse: %w", err)
		}
	}
	intent := s.store.Snapshot()
	home, paths, err := s.registry.PathsWithHome(intent)
	if err != nil {
		return nil, nil, capability, fmt.Errorf("clashpulse: managed resources are unavailable (run clashpulse refresh): %w", err)
	}
	data, groups, err := s.renderGroupsWithHome(ctx, profile, intent, home, paths, capability)
	if err != nil {
		return nil, nil, capability, fmt.Errorf("clashpulse: render config: %w", err)
	}
	return data, groups, capability, nil
}

// writeRedactedCopy writes the shareable copy and prints only its path; the
// redacted file is for sharing, so no run command points at it.
func writeRedactedCopy(stateDir string, data []byte) (string, error) {
	home, _ := os.UserHomeDir()
	out, err := mihomo.Redact(data, home)
	if err != nil {
		return "", fmt.Errorf("clashpulse: redact config: %w", err)
	}
	path := filepath.Join(stateDir, "mihomo-redacted.yaml")
	if err := config.Write(path, out); err != nil {
		return "", fmt.Errorf("clashpulse: write redacted config: %w", err)
	}
	return fmt.Sprintf("%s\n# redacted copy for sharing, not for running\n", shellQuote(path)), nil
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
