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
	"github.com/fishman/clashpulse/mihomo"
)

// groupState is what a fresh start restores for one select group: ClashPulse's
// automation flag and the user's manual pick. url-test and fallback groups
// keep Mihomo's own automation and are never stored.
type groupState struct {
	Automation bool   `json:"automation"`
	Selected   string `json:"selected,omitempty"`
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

// focusGroup remembers the group the user opened and applies its stored
// automation right away, so the switch needs no node press.
func (s *runtimeService) focusGroup(ctx context.Context, id string) error {
	group, ok := s.groups[id]
	if !ok || !latencyManaged(group) {
		return nil
	}
	s.snapshot.FocusedGroup = id
	s.updateGroups(func(f *groupsFile) { f.Last = group.Name })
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
}
