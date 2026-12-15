package mihomo

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"
)

// DeclaredGroups lists the selectable groups of a rendered configuration in
// declared order, for display while the controller is unavailable. Selection
// is empty: only the controller knows it.
func DeclaredGroups(rendered []byte) ([]Group, error) {
	var document struct {
		Groups []struct {
			Name    string   `yaml:"name"`
			Type    string   `yaml:"type"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(rendered, &document); err != nil {
		return nil, fmt.Errorf("mihomo: read declared groups: %w", err)
	}
	var groups []Group
	for _, group := range document.Groups {
		if IsProbeName(group.Name) || (group.Type != "select" && group.Type != "url-test") {
			continue
		}
		groups = append(groups, Group{Name: group.Name, Type: group.Type, Proxies: slices.DeleteFunc(group.Proxies, IsProbeName)})
	}
	return groups, nil
}
