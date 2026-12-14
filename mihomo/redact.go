package mihomo

import (
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// redactKeep is the allow-list of string-valued fields whose value is
// structure, not identity. Every other string value is redacted.
var redactKeep = map[string]bool{
	"type": true, "mode": true, "log-level": true, "behavior": true, "format": true, "cipher": true, "network": true,
	"flow": true, "method": true, "strategy": true, "stack": true, "enhanced-mode": true, "find-process-mode": true,
	"client-fingerprint": true, "global-client-fingerprint": true, "ip-version": true,
}

var redactSecretKeys = map[string]bool{"uuid": true, "auth": true, "auth-str": true, "psk": true, "headers": true}

var redactSecretSuffixes = []string{"key", "token", "password", "secret", "psk"}

// redactNameKeys hold references to proxies, groups, providers, or the
// subscription name; they map to placeholders.
var redactNameKeys = map[string]bool{"name": true, "proxies": true, "use": true, "dialer-proxy": true, "proxy": true, "subscription": true}

var redactKeyedByName = map[string]bool{"proxy-providers": true, "rule-providers": true, "sub-rules": true}

var redactBuiltinTargets = map[string]bool{"DIRECT": true, "REJECT": true, "REJECT-DROP": true, "PASS": true, "COMPATIBLE": true, "GLOBAL": true}

var redactPayloadKeep = map[string]bool{"DST-PORT": true, "SRC-PORT": true, "IN-PORT": true, "NETWORK": true}

var redactRuleKeepParams = map[string]bool{"no-resolve": true, "src": true}

var (
	redactRuleType = regexp.MustCompile(`^[A-Z0-9-]+$`)
	redactIPv4     = regexp.MustCompile(`\d{1,3}(\.\d{1,3}){3}`)
	redactIPv6     = regexp.MustCompile(`(?i)[0-9a-f]*:[0-9a-f]*:[0-9a-f:.]*`)
)

const redactedValue = "redacted"

type redactor struct {
	home   string
	names  map[string]string
	counts map[string]int
}

// Redact returns a copy of a generated Mihomo configuration that is safe to
// share: structure, types, and rule kinds stay; secrets, addresses, names,
// domains, and home paths are replaced. It is an allow-list: a string value
// not known to be structure is redacted.
func Redact(data []byte, home string) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("mihomo: config is not a mapping")
	}
	root := doc.Content[0]
	r := &redactor{home: home, names: map[string]string{}, counts: map[string]int{}}
	expandAliases(root)
	r.collect(root)
	r.walk(root, "")
	return yaml.Marshal(&doc)
}

func expandAliases(n *yaml.Node) {
	for i, c := range n.Content {
		if c.Kind == yaml.AliasNode && c.Alias != nil {
			n.Content[i] = cloneNode(c.Alias)
		}
		expandAliases(n.Content[i])
	}
}

func cloneNode(n *yaml.Node) *yaml.Node {
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = cloneNode(child)
	}
	return &c
}

// place maps a value to a stable numbered placeholder; the first prefix wins.
func (r *redactor) place(prefix, value string) string {
	if p, ok := r.names[value]; ok {
		return p
	}
	r.counts[prefix]++
	p := fmt.Sprintf("%s-%d", prefix, r.counts[prefix])
	r.names[value] = p
	return p
}

// collect registers every proxy, group, provider, and sub-rule name in
// document order so references anywhere map to the same placeholder.
func (r *redactor) collect(root *yaml.Node) {
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i].Value, root.Content[i+1]
		switch key {
		case "proxies", "proxy-groups":
			prefix := "proxy"
			if key == "proxy-groups" {
				prefix = "group"
			}
			for _, item := range value.Content {
				for j := 0; item.Kind == yaml.MappingNode && j+1 < len(item.Content); j += 2 {
					if item.Content[j].Value == "name" && item.Content[j+1].Kind == yaml.ScalarNode {
						r.place(prefix, item.Content[j+1].Value)
					}
				}
			}
		case "proxy-providers", "rule-providers", "sub-rules":
			prefix := "provider"
			if key == "sub-rules" {
				prefix = "sub-rule"
			}
			for j := 0; j+1 < len(value.Content); j += 2 {
				r.place(prefix, value.Content[j].Value)
			}
		}
	}
}

func (r *redactor) name(s string) string {
	if redactBuiltinTargets[s] {
		return s
	}
	if p, ok := r.names[s]; ok {
		return p
	}
	return redactedValue
}

func secretKey(key string) bool {
	if redactSecretKeys[key] {
		return true
	}
	for _, suffix := range redactSecretSuffixes {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	return false
}

func (r *redactor) walk(n *yaml.Node, key string) {
	n.HeadComment, n.LineComment, n.FootComment, n.Anchor = "", "", "", ""
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			k.HeadComment, k.LineComment, k.FootComment = "", "", ""
			if redactKeyedByName[key] {
				k.Value = r.name(k.Value)
			} else if key == "nameserver-policy" || key == "hosts" {
				k.Value = r.policyKey(k.Value)
			}
			child := strings.ToLower(k.Value)
			if key == "sub-rules" {
				child = "rules"
			} else if redactKeyedByName[key] {
				child = key + "/item"
			}
			if secretKey(child) {
				redactAll(v)
				continue
			}
			r.walk(v, child)
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if key == "rules" && item.Kind == yaml.ScalarNode {
				item.Value, item.Style, item.Tag = r.rule(item.Value), 0, "!!str"
				continue
			}
			r.walk(item, key)
		}
	case yaml.ScalarNode:
		r.scalar(n, key)
	}
}

func (r *redactor) policyKey(k string) string {
	if set, ok := strings.CutPrefix(k, "rule-set:"); ok {
		return "rule-set:" + r.name(set)
	}
	return r.place("domain", k)
}

func redactAll(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment, n.Anchor = "", "", "", ""
	if n.Kind == yaml.ScalarNode {
		n.Value, n.Style, n.Tag = redactedValue, 0, "!!str"
		return
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue
		}
		redactAll(c)
	}
}

func (r *redactor) scalar(n *yaml.Node, key string) {
	if n.ShortTag() != "!!str" {
		return
	}
	s := n.Value
	switch {
	case r.home != "" && (s == r.home || strings.HasPrefix(s, r.home+"/")):
		s = "<home>"
	case key == "subscription":
		s = r.place("subscription", s)
	case redactNameKeys[key]:
		s = r.name(s)
	case redactKeep[key] && !redactIPv4.MatchString(s) && !redactIPv6.MatchString(s):
	default:
		s = redactedValue
	}
	n.Value, n.Style, n.Tag = s, 0, "!!str"
}

// rule keeps the rule type, port and network payloads, and known flags;
// targets map to placeholders and every other payload is redacted.
func (r *redactor) rule(rule string) string {
	parts := strings.Split(rule, ",")
	typ := strings.ToUpper(strings.TrimSpace(parts[0]))
	if !redactRuleType.MatchString(typ) {
		return redactedValue
	}
	var flags []string
	for len(parts) > 1 && redactRuleKeepParams[strings.TrimSpace(parts[len(parts)-1])] {
		flags = append([]string{strings.TrimSpace(parts[len(parts)-1])}, flags...)
		parts = parts[:len(parts)-1]
	}
	out := []string{typ}
	switch {
	case typ == "MATCH" && len(parts) >= 2:
		out = append(out, r.name(strings.TrimSpace(parts[len(parts)-1])))
	case len(parts) < 3:
		return redactedValue
	case typ == "RULE-SET":
		out = append(out, r.name(strings.TrimSpace(parts[1])), r.name(strings.TrimSpace(parts[len(parts)-1])))
	default:
		payload := redactedValue
		if redactPayloadKeep[typ] && len(parts) == 3 {
			payload = strings.TrimSpace(parts[1])
		}
		out = append(out, payload, r.name(strings.TrimSpace(parts[len(parts)-1])))
	}
	return strings.Join(append(out, flags...), ",")
}
