package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/fishman/clashpulse/config"
	"github.com/fishman/clashpulse/core"
	"github.com/fishman/clashpulse/mihomo"
)

// groupState is what a fresh start restores for one select group: ClashPulse's
// automation flag and the user's manual pick. url-test and fallback groups
// keep Mihomo's own automation and are never stored.
type groupState struct {
	Automation bool   `json:"automation"`
	Selected   string `json:"selected,omitempty"`
	// Node is the last real node in use, put back when routing returns here.
	Node string `json:"node,omitempty"`
}

// groupsFile is groups.json: per-group state keyed by group name, and the
// last group the user opened.
type groupsFile struct {
	Last   string                `json:"last,omitempty"`
	Groups map[string]groupState `json:"groups"`
}

func (s *runtimeService) groupStatePath() string { return filepath.Join(s.stateDir, "groups.json") }

func (s *runtimeService) loadGroups() (groupsFile, error) {
	data, err := os.ReadFile(s.groupStatePath())
	if errors.Is(err, os.ErrNotExist) {
		return groupsFile{}, nil
	}
	var file groupsFile
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	return file, err
}

// updateGroups rewrites groups.json after update; a corrupt file is replaced.
func (s *runtimeService) updateGroups(update func(*groupsFile)) {
	file, err := s.loadGroups()
	if err != nil {
		file = groupsFile{}
	}
	if file.Groups == nil {
		file.Groups = make(map[string]groupState)
	}
	update(&file)
	data, err := json.Marshal(file)
	if err == nil {
		err = config.Write(s.groupStatePath(), data)
	}
	if err != nil {
		s.reportError("save_group_state", err)
	}
}

// storeGroup updates one select group's stored state; other kinds are ignored.
func (s *runtimeService) storeGroup(group mihomo.Group, update func(*groupState)) {
	if !latencyManaged(group) {
		return
	}
	s.updateGroups(func(f *groupsFile) {
		state := f.Groups[group.Name]
		update(&state)
		f.Groups[group.Name] = state
	})
}

// storeAutomation records a flag; turning automation on drops the manual pick.
func (s *runtimeService) storeAutomation(group mihomo.Group, enabled bool) {
	s.storeGroup(group, func(st *groupState) {
		st.Automation = enabled
		if enabled {
			st.Selected = ""
		}
	})
}

func (s *runtimeService) logRestore(message string) {
	s.appendDiagnostic(diagnosticEvent{Kind: "restore_group", Severity: "info", Message: message, At: time.Now().UTC()})
}

// applyStored makes a group's stored automation flag the live one; it reports
// whether anything changed.
func (s *runtimeService) applyStored(id string, state groupState) (bool, error) {
	if s.automation[id] == state.Automation {
		return false, nil
	}
	if err := s.persistGroupAutomation(id, state.Automation); err != nil {
		return false, err
	}
	s.automation[id] = state.Automation
	return true, nil
}

// routeGroup makes Mihomo use group: it is selected in every select group that
// lists it, and a select group that is itself routed elsewhere goes back to
// its last real node. A parent's real node is recorded before a group takes over.
func (s *runtimeService) routeGroup(ctx context.Context, group mihomo.Group) error {
	file, _ := s.loadGroups()
	picks := make(map[string]string)
	for _, parent := range s.groups {
		if !latencyManaged(parent) {
			continue
		}
		switch {
		case parent.Name != group.Name && slices.Contains(parent.Proxies, group.Name):
			if !s.isGroup(parent.Selected) && parent.Selected != "" {
				s.storeGroup(parent, func(st *groupState) { st.Node = parent.Selected })
			}
			picks[parent.Name] = group.Name
		case parent.Name == group.Name && s.isGroup(parent.Selected):
			if node := file.Groups[parent.Name].Node; slices.Contains(parent.Proxies, node) {
				picks[parent.Name] = node
			} else if real := s.firstRealMember(parent); real != "" {
				picks[parent.Name] = real
			}
		}
	}
	if len(picks) == 0 && core.IsURLTestType(group.Type) {
		// Silent failure is what hid this once: say why nothing moved.
		s.logRestore("auto group is not listed by any select group; Mihomo cannot be routed through it")
	}
	return s.restoreSelections(ctx, picks)
}

func (s *runtimeService) isGroup(name string) bool {
	_, ok := s.groups[opaqueID(name)]
	return ok
}

func (s *runtimeService) firstRealMember(group mihomo.Group) string {
	for _, name := range group.Proxies {
		if !s.isGroup(name) && name != core.TargetDirect {
			return name
		}
	}
	return ""
}

// focusGroup remembers the group the user opened, routes Mihomo through it,
// and applies its stored automation, so the switch needs no node press.
func (s *runtimeService) focusGroup(ctx context.Context, id string) error {
	group, ok := s.groups[id]
	if !ok {
		return nil
	}
	s.snapshot.FocusedGroup = id
	s.updateGroups(func(f *groupsFile) { f.Last = group.Name })
	if err := s.routeGroup(ctx, group); err != nil {
		return err
	}
	if !latencyManaged(group) {
		return nil
	}
	file, err := s.loadGroups()
	if err != nil {
		return nil
	}
	if state, ok := file.Groups[group.Name]; ok {
		if changed, err := s.applyStored(id, state); err != nil || !changed {
			return err
		}
		return s.refreshGroups(ctx)
	}
	return nil
}

// restoreStored reapplies stored flags and picks after a fresh start; picks go
// through restoreSelections. Entries that no longer fit are skipped, one line each.
func (s *runtimeService) restoreStored(ctx context.Context) {
	file, err := s.loadGroups()
	if err != nil {
		s.logRestore("stored group state ignored: unreadable file")
		return
	}
	if _, ok := s.groups[opaqueID(file.Last)]; ok && file.Last != "" {
		s.snapshot.FocusedGroup = opaqueID(file.Last)
	}
	picks := make(map[string]string, len(file.Groups))
	for name, state := range file.Groups {
		id := opaqueID(name)
		group, ok := s.groups[id]
		if !ok || !latencyManaged(group) {
			s.logRestore("stored group state skipped: group no longer exists")
			continue
		}
		if _, err := s.applyStored(id, state); err != nil {
			s.reportError("restore_group", err)
			continue
		}
		switch {
		case state.Selected == "":
		case !slices.Contains(group.Proxies, state.Selected):
			s.logRestore("stored selection skipped: node no longer exists")
		default:
			picks[name] = state.Selected
			s.manualOverride[id] = true
		}
	}
	// A failed pick never blocks a start.
	if err := s.restoreSelections(ctx, picks); err != nil {
		s.logRestore("stored selections not applied")
	}
	if last, ok := s.groups[opaqueID(file.Last)]; ok {
		if err := s.routeGroup(ctx, last); err != nil {
			s.logRestore("stored group route not applied")
		}
	}
}
