package mihomo

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const redactFixture = `mixed-port: 7890
mode: rule
log-level: debug
secret: ctl-secret-9
external-controller: 192.0.2.7:9090
subscription: Acme Premium Plan
proxies:
  - name: hk-edge-01
    type: trojan
    server: edge1.provider.example.net
    port: 443
    password: hunter2-pass
    sni: cdn.provider.example.net
    headers:
      X-Token: header-secret-1
  - name: us-edge-02
    type: vless
    server: 198.51.100.9
    port: 8443
    uuid: 11111111-2222-3333-4444-555555555555
    reality-opts:
      public-key: pubkey-abc
      short-id: sid-77
    custom-field: custom-string-value
proxy-groups:
  - name: Auto Pick
    type: url-test
    proxies: [hk-edge-01, us-edge-02, DIRECT]
    url: http://probe.provider.example.net/generate_204
  - name: Main
    type: select
    proxies: [Auto Pick, hk-edge-01]
    use: [airport-feed]
proxy-providers:
  airport-feed:
    type: http
    url: https://sub.provider.example.net/token-xyz
    path: /home/alice/.config/clashpulse/feed.yaml
rule-providers:
  cn-list:
    type: http
    behavior: domain
    url: https://lists.provider.example.net/cn.txt
    path: ./ruleset/cn.yaml
dns:
  listen: 127.0.0.1:1053
  nameserver-policy:
    "rule-set:cn-list": [223.5.5.5]
    "corp.example.org": [10.0.0.53]
rules:
  - DOMAIN-SUFFIX,bank.example.org,Main
  - DOMAIN,www.example.com,hk-edge-01
  - IP-CIDR,203.0.113.0/24,Auto Pick,no-resolve
  - GEOSITE,netflix,Main
  - GEOIP,CN,DIRECT
  - DST-PORT,22,DIRECT
  - RULE-SET,cn-list,DIRECT
  - MATCH,Main
`

func TestRedactRemovesIdentifyingValuesKeepsStructure(t *testing.T) {
	out, err := Redact([]byte(redactFixture), "/home/alice")
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, secret := range []string{
		"ctl-secret-9", "192.0.2.7", "Acme Premium", "hk-edge-01", "us-edge-02", "edge1.provider", "provider.example.net", "hunter2-pass",
		"cdn.provider", "header-secret-1", "198.51.100.9", "11111111-2222", "pubkey-abc", "sid-77", "custom-string-value", "Auto Pick",
		"airport-feed", "cn-list", "token-xyz", "/home/alice", "127.0.0.1", "223.5.5.5", "corp.example.org", "10.0.0.53",
		"bank.example.org", "www.example.com", "203.0.113.0", "netflix", "feed.yaml", "cn.yaml",
	} {
		if strings.Contains(text, secret) {
			t.Errorf("redacted output leaks %q", secret)
		}
	}
	var doc struct {
		Mode    string `yaml:"mode"`
		Proxies []struct {
			Name, Type string
			Port       int
		}
		Groups []struct {
			Name, Type string
			Proxies    []string
			Use        []string
		} `yaml:"proxy-groups"`
		Rules []string
	}
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Mode != "rule" || len(doc.Proxies) != 2 || doc.Proxies[0].Type != "trojan" || doc.Proxies[1].Type != "vless" || doc.Proxies[0].Port != 443 {
		t.Fatalf("structure lost: %+v", doc)
	}
	if doc.Groups[0].Type != "url-test" || doc.Groups[1].Type != "select" {
		t.Fatalf("group types lost: %+v", doc.Groups)
	}
	p1, p2 := doc.Proxies[0].Name, doc.Proxies[1].Name
	g1, g2 := doc.Groups[0].Name, doc.Groups[1].Name
	if p1 != "proxy-1" || p2 != "proxy-2" || g1 != "group-1" || g2 != "group-2" {
		t.Fatalf("placeholders: %s %s %s %s", p1, p2, g1, g2)
	}
	if got := strings.Join(doc.Groups[0].Proxies, ","); got != "proxy-1,proxy-2,DIRECT" {
		t.Fatalf("group members = %s", got)
	}
	if got := strings.Join(doc.Groups[1].Proxies, ",") + "|" + strings.Join(doc.Groups[1].Use, ","); got != "group-1,proxy-1|provider-1" {
		t.Fatalf("group 2 refs = %s", got)
	}
	want := []string{
		"DOMAIN-SUFFIX,redacted,group-2", "DOMAIN,redacted,proxy-1", "IP-CIDR,redacted,group-1,no-resolve", "GEOSITE,redacted,group-2",
		"GEOIP,redacted,DIRECT", "DST-PORT,22,DIRECT", "RULE-SET,provider-2,DIRECT", "MATCH,group-2",
	}
	if strings.Join(doc.Rules, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rules = %q", doc.Rules)
	}
	if !strings.Contains(text, "rule-set:provider-2") || !strings.Contains(text, "<home>") {
		t.Fatalf("rule-set key or home path not mapped:\n%s", text)
	}
}

func TestRedactIsDeterministic(t *testing.T) {
	a, _ := Redact([]byte(redactFixture), "/home/alice")
	b, _ := Redact([]byte(redactFixture), "/home/alice")
	if string(a) != string(b) {
		t.Fatal("redaction is not stable")
	}
}
