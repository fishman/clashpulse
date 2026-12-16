package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/mihomo"
)

func TestCompatibilityFailureIdentifiesResourceWithoutSourceURL(t *testing.T) {
	issue := fmt.Errorf("mihomo: resource %q requires geoip.dat capability; source https://provider.example/path?token=secret", "geo")
	got := compatibilityFailure(issue)
	if !strings.Contains(got, "geo") || !strings.Contains(got, "geoip.dat") || strings.Contains(got, "secret") || strings.Contains(got, "provider.example") {
		t.Fatalf("compatibility result = %q", got)
	}
	if got := compatibilityFailure(fmt.Errorf("clashpulse: bundled Mihomo is not installed")); got != "bundled Mihomo is not installed" {
		t.Fatalf("bundle availability = %q", got)
	}
	if got := compatibilityFailure(fmt.Errorf("bundled Mihomo failed verification")); got != "bundled Mihomo failed verification" {
		t.Fatalf("bundle verification = %q", got)
	}
}

func TestActivationCapabilityNamesManagedResource(t *testing.T) {
	home := t.TempDir()
	service := &runtimeService{controllerAddress: "127.0.0.1:9090", secret: "test-secret"}
	intent := config.Snapshot{
		DNS:       config.DNS{Listen: "127.0.0.1:1053"},
		Resources: []config.Resource{{ID: "geosite", Kind: config.ResourceGeoSite, Format: config.FormatDAT, Enabled: true, URL: "https://private.invalid/?token=private"}},
	}
	_, err := service.renderWithHome(context.Background(), []byte("proxies:\n  - name: alpha\n    type: direct\n"), intent, home,
		map[string]string{"geosite": filepath.Join(home, "geosite.dat")}, mihomo.Capability{})
	public, ok := core.PublicActivation(err)
	if !ok || public.Stage != core.ActivationBinary || public.ResourceID != "geosite" ||
		!strings.Contains(public.Error(), "geosite") || strings.Contains(public.Error(), "private") || strings.Contains(public.Error(), "://") {
		t.Fatalf("capability failure lost resource or leaked source: %v", err)
	}
}

func TestRenderDropsProviderInfoItems(t *testing.T) {
	service := &runtimeService{controllerAddress: "127.0.0.1:9090", secret: "test-secret"}
	profile := []byte("proxies:\n  - name: \"剩余流量：1 GB\"\n    type: direct\n  - name: alpha\n    type: direct\nproxy-groups:\n  - name: g\n    type: select\n    proxies: [\"剩余流量：1 GB\", alpha]\n")
	got, groups, err := service.renderGroupsWithHome(context.Background(), profile, config.Snapshot{DNS: config.DNS{Listen: "127.0.0.1:1053"}}, t.TempDir(), nil, mihomo.Capability{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "剩余") || len(groups) != 1 || len(groups[0].Proxies) != 1 || groups[0].Proxies[0] != "alpha" {
		t.Fatalf("info item rendered: %s %+v", got, groups)
	}
}
