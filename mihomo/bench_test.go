package mihomo

import (
	"fmt"
	"strings"
	"testing"

	"github.com/fishman/clashpulse/config"
)

func benchProfile(nodes int) []byte {
	var b strings.Builder
	b.WriteString("proxies:\n")
	for i := range nodes {
		fmt.Fprintf(&b, "  - {name: n%d, type: trojan, server: s%d.example.com, port: 443, password: p%d}\n", i, i, i)
	}
	b.WriteString("proxy-groups:\n  - {name: top, type: select, proxies: [auto")
	for i := range nodes {
		fmt.Fprintf(&b, ", n%d", i)
	}
	b.WriteString("]}\n  - {name: auto, type: url-test, interval: 300, proxies: [")
	for i := range nodes {
		fmt.Fprintf(&b, "n%d,", i)
	}
	b.WriteString("]}\nrules:\n  - MATCH,top\n")
	return []byte(b.String())
}

func BenchmarkRender(b *testing.B) {
	profile := benchProfile(500)
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := RenderWithGroups(profile, config.Snapshot{}, ManagedPaths{}, ControllerSettings{Address: "127.0.0.1:9090", Secret: "s"}, Capability{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRedact(b *testing.B) {
	profile := benchProfile(500)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Redact(profile, "/home/u"); err != nil {
			b.Fatal(err)
		}
	}
}
