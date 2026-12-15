package mihomo

import (
	"slices"
	"testing"
)

func TestDeclaredGroupsKeepsOrderAndTypeAndSkipsProbeGroups(t *testing.T) {
	config := "proxy-groups:\n  - name: main\n    type: select\n    proxies: [b, a, DIRECT]\n  - name: auto\n    type: url-test\n    proxies: [a, b]\n  - name: " + ProbeName(1) + "\n    type: select\n    proxies: [a]\n  - name: other\n    type: relay\n    proxies: [a]\n"
	groups, err := DeclaredGroups([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].Name != "main" || groups[0].Type != "select" || !slices.Equal(groups[0].Proxies, []string{"b", "a", "DIRECT"}) || groups[1].Name != "auto" || groups[1].Type != "url-test" {
		t.Fatalf("groups = %+v", groups)
	}
	if groups[0].Selected != "" {
		t.Fatal("declared group carries a selection")
	}
}
