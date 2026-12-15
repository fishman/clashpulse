package app

import (
	"context"
	"sort"

	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/mihomo"
)

// showDeclared fills the snapshot's groups and proxies from the active
// profile, for use while Mihomo is off or not yet reporting. Entries carry no
// selection or measurement. Any failure leaves the empty state. The caller
// publishes.
func (s *runtimeService) showDeclared(ctx context.Context) {
	s.snapshot.Groups, s.snapshot.Proxies = nil, nil
	rendered, _, err := s.renderActive(ctx)
	if err != nil {
		return
	}
	declared, err := mihomo.DeclaredGroups(rendered)
	if err != nil {
		return
	}
	for groupIndex, group := range declared {
		id := opaqueID(group.Name)
		view := core.GroupSnapshot{ID: id, Label: proxyDisplayLabel(group.Name, "Group", groupIndex+1), Type: group.Type, NotRunning: true}
		labels := make(map[string]int, len(group.Proxies))
		for proxyIndex, name := range group.Proxies {
			proxyID := opaqueID(name)
			view.Proxies = append(view.Proxies, proxyID)
			label := uniqueLabel(proxyDisplayLabel(name, "Proxy", proxyIndex+1), labels)
			s.snapshot.Proxies = append(s.snapshot.Proxies, core.ProxySnapshot{ID: proxyID, GroupID: id, Label: label})
		}
		s.snapshot.Groups = append(s.snapshot.Groups, view)
	}
	sort.Slice(s.snapshot.Groups, func(i, j int) bool { return s.snapshot.Groups[i].ID < s.snapshot.Groups[j].ID })
	sort.Slice(s.snapshot.Proxies, func(i, j int) bool {
		if s.snapshot.Proxies[i].GroupID == s.snapshot.Proxies[j].GroupID {
			return s.snapshot.Proxies[i].ID < s.snapshot.Proxies[j].ID
		}
		return s.snapshot.Proxies[i].GroupID < s.snapshot.Proxies[j].GroupID
	})
}
