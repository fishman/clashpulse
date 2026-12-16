package mihomo

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const propertyRuns = 3000

func randProfile(r *rand.Rand) map[string]any {
	nodes := []any{}
	names := []string{}
	for i := range 1 + r.Intn(4) {
		name := fmt.Sprintf("n%d", i)
		names = append(names, name)
		nodes = append(nodes, map[string]any{"name": name, "type": "direct"})
	}
	kinds := []string{"select", "url-test", "fallback", "relay", "select"}
	groupNames := []string{"g0", "g1", "g2", "g3"}
	groups := []any{}
	for i := range r.Intn(5) {
		pool := append(append(append([]string{}, names...), groupNames...), "DIRECT", "junk")
		var members []any
		for range r.Intn(5) {
			members = append(members, pool[r.Intn(len(pool))])
		}
		group := map[string]any{"name": groupNames[i], "type": kinds[r.Intn(len(kinds))], "proxies": members}
		if r.Intn(5) == 0 {
			group["use"] = []any{"prov"}
		}
		groups = append(groups, group)
	}
	return map[string]any{"proxies": nodes, "proxy-groups": groups}
}

func TestPropertyRenderSimpleGroupsInvariants(t *testing.T) {
	for seed := int64(0); seed < propertyRuns; seed++ {
		r := rand.New(rand.NewSource(seed))
		doc := randProfile(r)
		nodes := map[string]bool{}
		for _, n := range doc["proxies"].([]any) {
			nodes[n.(map[string]any)["name"].(string)] = true
		}
		hasAuto := false
		for _, g := range doc["proxy-groups"].([]any) {
			if k := g.(map[string]any)["type"]; k == "url-test" || k == "fallback" {
				hasAuto = true
			}
		}
		renderSimpleGroups(doc)
		if !hasAuto {
			continue // documented: a profile without auto groups renders as is
		}
		groups, _ := doc["proxy-groups"].([]any)
		names := map[string]string{}
		for _, g := range groups {
			names[g.(map[string]any)["name"].(string)] = g.(map[string]any)["type"].(string)
		}
		for _, g := range groups {
			group := g.(map[string]any)
			members, _ := group["proxies"].([]any)
			if group["type"] == "fallback" {
				t.Fatalf("seed %d: fallback group survived", seed)
			}
			if _, use := group["use"]; len(members) == 0 && !use && (group["type"] == "select" || group["type"] == "url-test") {
				// Groups that never listed members are outside the rule; emptied ones must go.
				if _, had := group["proxies"]; had {
					t.Fatalf("seed %d: emptied group %v kept", seed, group["name"])
				}
			}
			for _, m := range members {
				name := m.(string)
				if group["type"] == "url-test" && !nodes[name] {
					t.Fatalf("seed %d: url-test member %q is not a node", seed, name)
				}
				if group["type"] == "select" && (names[name] == "fallback" || !nodes[name] && names[name] == "" && name != "DIRECT") {
					t.Fatalf("seed %d: select member %q is a fallback or unknown", seed, name)
				}
			}
		}
		// Idempotent.
		again := fmt.Sprint(doc)
		renderSimpleGroups(doc)
		if fmt.Sprint(doc) != again {
			t.Fatalf("seed %d: second pass changed the groups", seed)
		}
	}
}

var secretValues = []string{"hunter2-pw", "11111111-2222-3333-4444-555555555555", "tok-abc123", "203.0.113.9", "secret.example.net"}

func randConfig(r *rand.Rand) string {
	var b strings.Builder
	b.WriteString("mixed-port: 7890\nmode: rule\nproxies:\n")
	for i := range 1 + r.Intn(3) {
		fmt.Fprintf(&b, "  - name: node-%s-%d\n    type: trojan\n    server: %s\n    port: 443\n    password: %s\n    uuid: %s\n    sni: %s\n    custom-%d: %s\n",
			secretValues[r.Intn(len(secretValues))], i, secretValues[4], secretValues[0], secretValues[1], secretValues[4], i, secretValues[r.Intn(len(secretValues))])
	}
	fmt.Fprintf(&b, "secret: %s\nexternal-controller: %s:9090\nrules:\n  - DOMAIN,%s,DIRECT\n  - MATCH,DIRECT\n", secretValues[2], secretValues[3], secretValues[4])
	return b.String()
}

func TestPropertyRedactLeaksNothingAndIsStable(t *testing.T) {
	for seed := int64(0); seed < 500; seed++ {
		r := rand.New(rand.NewSource(seed))
		config := randConfig(r)
		out, err := Redact([]byte(config), "/home/u")
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secretValues {
			if strings.Contains(string(out), secret) {
				t.Fatalf("seed %d: %q leaked:\n%s", seed, secret, out)
			}
		}
		again, err := Redact(out, "/home/u")
		if err != nil {
			t.Fatal(err)
		}
		var a, b any
		_ = yaml.Unmarshal(out, &a)
		_ = yaml.Unmarshal(again, &b)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d: redacting twice changed the output:\n%s\n---\n%s", seed, out, again)
		}
	}
}
