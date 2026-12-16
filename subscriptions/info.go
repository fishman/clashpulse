package subscriptions

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Some providers publish traffic, expiry, and contact lines as pseudo-proxies.
// infoItems is the one table of recognised name prefixes; apply parses the
// rest of the name into usage and reports whether the value was well formed.
// A nil apply marks a line that is only removed.
var infoItems = []struct {
	prefix string
	apply  func(usage *Usage, value string) bool
}{
	{"剩余流量：", func(u *Usage, v string) bool { n, ok := parseSize(v); u.Total = n; return ok }},
	{"套餐到期：", func(u *Usage, v string) bool { n, ok := parseExpiry(v); u.ExpiresAt = n; return ok }},
	{"网址：", nil}, {"电报：", nil}, {"邮箱：", nil}, {"节点少请下载新客户端", nil}, {"⬇️国内访问地址", nil},
	{"http://", nil}, {"https://", nil},
}

var sizePattern = regexp.MustCompile(`^(?i)(\d+(?:\.\d+)?)\s*([KMGT]?)B$`)

// parseSize treats decimal and binary units alike: 1 KB is 1024 bytes.
func parseSize(value string) (int64, bool) {
	match := sizePattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return 0, false
	}
	number, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, false
	}
	shift := strings.Index("KMGT", strings.ToUpper(match[2])) + 1
	if match[2] == "" {
		shift = 0
	}
	return int64(number*float64(int64(1)<<(10*shift)) + 0.5), true
}

// parseExpiry maps "long-term" to 0, which means no expiry.
func parseExpiry(value string) (int64, bool) {
	value = strings.TrimSpace(value)
	if value == "长期有效" {
		return 0, true
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02", "2006/01/02"} {
		if at, err := time.Parse(layout, value); err == nil {
			return at.Unix(), true
		}
	}
	return 0, false
}

// ExtractInfo removes provider info lines from the document's proxies and
// group members and returns the usage they carry. dropped counts lines whose
// value could not be parsed.
func ExtractInfo(document map[string]any) (usage *Usage, dropped int) {
	proxies, ok := document["proxies"].([]any)
	if !ok {
		return nil, 0
	}
	found := &Usage{}
	removed := map[string]bool{}
	kept := make([]any, 0, len(proxies))
	for _, item := range proxies {
		entry, _ := item.(map[string]any)
		name, _ := entry["name"].(string)
		matched := false
		for _, info := range infoItems {
			if value, ok := strings.CutPrefix(name, info.prefix); ok {
				matched = true
				removed[name] = true
				if info.apply != nil && !info.apply(found, value) {
					dropped++
				}
				break
			}
		}
		if !matched {
			kept = append(kept, item)
		}
	}
	if len(removed) == 0 {
		return nil, 0
	}
	document["proxies"] = kept
	groups, _ := document["proxy-groups"].([]any)
	for _, item := range groups {
		group, _ := item.(map[string]any)
		members, ok := group["proxies"].([]any)
		if !ok {
			continue
		}
		filtered := make([]any, 0, len(members))
		for _, member := range members {
			if name, _ := member.(string); !removed[name] {
				filtered = append(filtered, member)
			}
		}
		group["proxies"] = filtered
	}
	if *found == (Usage{}) {
		found = nil
	}
	return found, dropped
}

// profileInfo reads info lines from a profile body without altering it.
func profileInfo(profile []byte) (*Usage, int) {
	var document map[string]any
	if yaml.Unmarshal(profile, &document) != nil {
		return nil, 0
	}
	return ExtractInfo(document)
}

// mergeInfo combines header usage with the remaining traffic an info line
// reports (info.Total holds the remaining bytes). The header gives the full
// volume; the remainder gives the true usage, so used = total - remaining.
// Without a header total, the remainder plus the header's used bytes is the
// total. A remainder above the header volume contradicts it and is ignored.
// The header still wins expiry.
func mergeInfo(header, info *Usage) *Usage {
	if header == nil {
		return info
	}
	merged := *header
	if info == nil {
		return &merged
	}
	switch {
	case merged.Total > 0 && info.Total > 0 && info.Total <= merged.Total:
		used := merged.Total - info.Total
		merged.Upload = min(merged.Upload, used)
		merged.Download = used - merged.Upload
	case merged.Total == 0 && info.Total > 0:
		merged.Total = info.Total + merged.Upload + merged.Download
	}
	if merged.ExpiresAt == 0 {
		merged.ExpiresAt = info.ExpiresAt
	}
	return &merged
}

// StripInfo returns the profile without provider info lines. A profile with
// none, or that does not parse, is returned as is.
func StripInfo(profile []byte) []byte {
	var document map[string]any
	if yaml.Unmarshal(profile, &document) != nil {
		return profile
	}
	before, _ := document["proxies"].([]any)
	count := len(before)
	ExtractInfo(document)
	if after, _ := document["proxies"].([]any); len(after) == count {
		return profile
	}
	stripped, err := yaml.Marshal(document)
	if err != nil {
		return profile
	}
	return stripped
}
