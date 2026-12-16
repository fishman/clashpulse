package monitor

import (
	"slices"
	"time"
)

// pullable reports whether a stream round may pull proxy: a pool member whose
// latest latency probe succeeded.
func pullable(selected, proxy string, samples []Sample, members map[string]bool) bool {
	return proxy != selected && members[proxy] && len(samples) > 0 && !sampleFailed(samples[len(samples)-1])
}

// downloadsDecide reports whether the selected node and every pulled
// candidate have MinCandidateSamples completed pulls.
func (r *groupRuntime) downloadsDecide(policy Policy, streams map[string][]StreamSample, members map[string]bool) bool {
	for _, proxy := range r.state.Proxies {
		if proxy != r.state.Selected && !pullable(r.state.Selected, proxy, recent(r.history[proxy], policy.WindowSize), members) {
			continue
		}
		if MeasureStreams(proxy, streams[proxy], policy.WindowSize).Completed < policy.MinCandidateSamples {
			return false
		}
	}
	return true
}

// waitingForPulls holds switches after one until the new node has its own pulls.
func (r *groupRuntime) waitingForPulls(policy Policy, streams map[string][]StreamSample) bool {
	if r.awaitNew == "" {
		return false
	}
	if r.state.Selected == r.awaitNew && MeasureStreams(r.awaitNew, streams[r.awaitNew], policy.WindowSize).Completed < policy.MinCandidateSamples {
		return true
	}
	// Pulls arrived, or the selection moved elsewhere (a pending switch keeps awaitOld).
	if r.state.Selected != r.awaitOld {
		r.awaitOld, r.awaitNew = "", ""
	}
	return false
}

func (r *groupRuntime) noteSwitch(d Decision) Decision {
	if d.Switch {
		r.awaitOld, r.awaitNew = d.Old, d.New
	}
	return d
}

// latencyRound decides a latency round under steady_stream; ok is false when
// downloads decide instead or the new node still lacks pulls.
func (r *groupRuntime) latencyRound(policy Policy, streams map[string][]StreamSample, members map[string]bool, now time.Time) (Decision, bool) {
	if r.downloadsDecide(policy, streams, members) || r.waitingForPulls(policy, streams) {
		return Decision{}, false
	}
	policy.SwitchPolicy = SwitchLowestLatency
	decision := Decide(policy, r.state, historySamples(r), now)
	// A dead selected node is not worth a full window of evidence.
	if !decision.Switch && r.selectedDown(policy) {
		policy.MinCandidateSamples = policy.MaxFailures
		decision = Decide(policy, r.state, historySamples(r), now)
	}
	return r.noteSwitch(decision), true
}

// selectedDown reports MaxFailures or more probes, every one failed.
func (r *groupRuntime) selectedDown(policy Policy) bool {
	window := recent(r.history[r.state.Selected], policy.WindowSize)
	return len(window) >= policy.MaxFailures && !slices.ContainsFunc(window, func(s Sample) bool { return !sampleFailed(s) })
}

// streamRound decides a stream round once downloads decide. The first
// download switch skips the speed streak; later ones keep it.
func (r *groupRuntime) streamRound(policy Policy, streams map[string][]StreamSample, members map[string]bool, now time.Time) (Decision, bool) {
	if !r.downloadsDecide(policy, streams, members) || r.waitingForPulls(policy, streams) {
		return Decision{}, false
	}
	state := r.state
	// Streaks live here: app refreshes of the group state drop them.
	if r.speedSelected == state.Selected {
		state.SpeedStreaks = r.speedStreaks
	}
	state.FirstDownload = !r.downloadSwitched
	decision := DecideSteady(policy, state, historySamples(r), streams, now)
	r.speedSelected, r.speedStreaks = state.Selected, decision.SpeedStreaks
	if decision.Switch {
		r.downloadSwitched = true
	}
	return r.noteSwitch(decision), true
}
