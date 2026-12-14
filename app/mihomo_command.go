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
	if os.IsNotExist(err) {
		return "", fmt.Errorf("clashpulse: no generated config yet; clashpulse has not started mihomo")
	}
	if err != nil {
		return "", fmt.Errorf("clashpulse: generated config unavailable")
	}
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
		if selection.Path, err = mihomo.InstallBundled(stateDir); err != nil {
			return "", fmt.Errorf("clashpulse: %w", err)
		}
	}
	binary, err := mihomo.Resolve(selection)
	if err != nil {
		return "", fmt.Errorf("clashpulse: %w", err)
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
