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

func (s *runtimeService) groupStatePath() string { return filepath.Join(s.stateDir, "groups.json") }

func (s *runtimeService) loadGroupStates() (map[string]groupState, error) {
	data, err := os.ReadFile(s.groupStatePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var states map[string]groupState
	return states, json.Unmarshal(data, &states)
}

// storeGroup updates one select group's stored state; other kinds are ignored.
func (s *runtimeService) storeGroup(group mihomo.Group, update func(*groupState)) {
	if !latencyManaged(group) {
		return
	}
	states, err := s.loadGroupStates()
	if err != nil || states == nil {
		states = make(map[string]groupState) // a corrupt file is replaced
	}
	state := states[group.Name]
	update(&state)
	states[group.Name] = state
	data, err := json.Marshal(states)
	if err == nil {
		err = config.Write(s.groupStatePath(), data)
	}
	if err != nil {
		s.reportError("save_group_state", err)
	}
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

// restoreStored reapplies stored flags and picks after a fresh start; picks go
// through restoreSelections. Entries that no longer fit are skipped, one line each.
func (s *runtimeService) restoreStored(ctx context.Context) {
	states, err := s.loadGroupStates()
	if err != nil {
		s.logRestore("stored group state ignored: unreadable file")
		return
	}
	picks := make(map[string]string, len(states))
	for name, state := range states {
		id := opaqueID(name)
		group, ok := s.groups[id]
		if !ok || !latencyManaged(group) {
			s.logRestore("stored group state skipped: group no longer exists")
			continue
		}
		if s.automation[id] != state.Automation {
			if err := s.persistGroupAutomation(id, state.Automation); err != nil {
				s.reportError("restore_group", err)
				continue
			}
			s.automation[id] = state.Automation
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
