package monitor

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"
)

// Properties run over seeded random inputs; a failure prints the seed case.
const propertyRuns = 3000

var propNames = []string{"a", "b", "c", "d", "e"}

func randSamples(r *rand.Rand, group, proxy string) []Sample {
	var out []Sample
	for i := range r.Intn(7) {
		s := Sample{Group: group, Proxy: proxy, FinishedAt: time.Unix(int64(100+r.Intn(50)+i), 0), Outcome: OutcomeSuccess, Latency: time.Duration(20+r.Intn(900)) * time.Millisecond}
		if r.Intn(4) == 0 {
			s.Outcome, s.Latency = OutcomeTimeout, 0
		}
		out = append(out, s)
	}
	return out
}

func randStreams(r *rand.Rand, proxy string) []StreamSample {
	var out []StreamSample
	outcomes := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess, StreamReset, StreamStall}
	for i := range r.Intn(7) {
		out = append(out, StreamSample{Proxy: proxy, FinishedAt: time.Unix(int64(100+i), 0), Bytes: 262144, Duration: time.Duration(200+r.Intn(3000)) * time.Millisecond, Outcome: outcomes[r.Intn(len(outcomes))]})
	}
	return out
}

var propNow = time.Unix(1000, 0)

func randState(r *rand.Rand, cooldown time.Duration) GroupState {
	proxies := propNames[:2+r.Intn(len(propNames)-1)]
	state := GroupState{Group: "g", Selected: proxies[r.Intn(len(proxies))], Proxies: proxies, ProbeEnabled: true, AutomationEnabled: r.Intn(5) != 0, ManualOverride: r.Intn(6) == 0, SwitchInFlight: r.Intn(8) == 0}
	switch r.Intn(4) {
	case 0:
		state.LastSwitchAt = time.Unix(int64(900+r.Intn(200)), 0)
	case 1: // exactly one cooldown ago: the boundary
		state.LastSwitchAt = propNow.Add(-cooldown)
	}
	return state
}

// guardReason is the independent statement of the guard order: manual
// override, automation off, switch in flight, then cooldown (expiring exactly
// at its boundary).
func guardReason(state GroupState, policy Policy, now time.Time) string {
	switch {
	case state.ManualOverride:
		return ReasonManualOverride
	case !state.AutomationEnabled:
		return ReasonAutomationDisabled
	case state.SwitchInFlight:
		return ReasonSwitchInFlight
	case state.LastSwitchAt.After(now) || !state.LastSwitchAt.IsZero() && now.Sub(state.LastSwitchAt) < policy.Cooldown:
		return ReasonCooldown
	}
	return ""
}

func checkDecision(t *testing.T, name string, seed int64, state GroupState, policy Policy, now time.Time, d Decision) {
	t.Helper()
	want := guardReason(state, policy, now)
	if want != "" && (d.Switch || d.Reason != want) {
		t.Fatalf("%s seed %d: guard %q gave %+v", name, seed, want, d)
	}
	if want == "" && slices.Contains([]string{ReasonManualOverride, ReasonAutomationDisabled, ReasonSwitchInFlight, ReasonCooldown}, d.Reason) {
		t.Fatalf("%s seed %d: guard reason %q with no guard active", name, seed, d.Reason)
	}
	if !d.Switch {
		return
	}
	switch {
	case d.New == "" || d.New == d.Old || d.Old != state.Selected:
		t.Fatalf("%s seed %d: switch %q -> %q from selected %q", name, seed, d.Old, d.New, state.Selected)
	case !slices.Contains(state.Proxies, d.New):
		t.Fatalf("%s seed %d: switched to %q outside the group", name, seed, d.New)
	case state.ManualOverride || !state.AutomationEnabled || state.SwitchInFlight:
		t.Fatalf("%s seed %d: switched despite guard %+v", name, seed, state)
	case !state.LastSwitchAt.IsZero() && now.Sub(state.LastSwitchAt) < policy.Cooldown:
		t.Fatalf("%s seed %d: switched inside the cooldown", name, seed)
	}
}

func TestPropertyDecisionsRespectGuardsAndMembership(t *testing.T) {
	for seed := int64(0); seed < propertyRuns; seed++ {
		r := rand.New(rand.NewSource(seed))
		policy := DefaultPolicy()
		policy.Jitter = 0
		policy.Cooldown = time.Duration(r.Intn(300)) * time.Second
		for _, kind := range []string{SwitchLowestLatency, SwitchFailover} {
			policy.SwitchPolicy = kind
			state := randState(r, policy.Cooldown)
			var latency []Sample
			streams := map[string][]StreamSample{}
			for _, p := range state.Proxies {
				latency = append(latency, randSamples(r, "g", p)...)
				streams[p] = randStreams(r, p)
			}
			now := time.Unix(1000, 0)
			checkDecision(t, kind, seed, state, policy, now, Decide(policy, state, latency, now))
		}
		policy.SwitchPolicy = SwitchSteadyStream
		state := randState(r, policy.Cooldown)
		var latency []Sample
		streams := map[string][]StreamSample{}
		for _, p := range state.Proxies {
			latency = append(latency, randSamples(r, "g", p)...)
			streams[p] = randStreams(r, p)
		}
		now := time.Unix(1000, 0)
		d := DecideSteady(policy, state, latency, streams, now)
		checkDecision(t, "steady", seed, state, policy, now, d)
		if d.Switch {
			window := newest(streams[d.New], policy.WindowSize, streamFinished)
			if len(window) == 0 || MeasureStreams(d.New, window, 0).Completed == 0 {
				t.Fatalf("steady seed %d: switched to %q without a completed download", seed, d.New)
			}
		}
	}
}

func TestPropertyStreamTargets(t *testing.T) {
	for seed := int64(0); seed < propertyRuns; seed++ {
		r := rand.New(rand.NewSource(seed))
		state := randState(r, 0)
		state.AutomationEnabled = r.Intn(4) != 0
		history := map[string]map[string][]Sample{"g": {}}
		members := map[string]bool{}
		lastPull := map[string]time.Time{}
		for _, p := range state.Proxies {
			history["g"][p] = randSamples(r, "g", p)
			members[p] = r.Intn(5) != 0
			lastPull[p] = time.Unix(int64(r.Intn(100)), 0)
		}
		requested := r.Intn(2) == 0
		out := streamTargets([]GroupState{state}, history, members, lastPull, 5, r.Intn(5), requested)
		seen := map[string]bool{}
		for _, p := range out {
			samples := recent(history["g"][p], 5)
			switch {
			case seen[p]:
				t.Fatalf("seed %d: %q pulled twice", seed, p)
			case !members[p]:
				t.Fatalf("seed %d: pulled non-member %q", seed, p)
			case p != state.Selected && (len(samples) == 0 || sampleFailed(samples[len(samples)-1])):
				t.Fatalf("seed %d: pulled %q whose latest probe failed", seed, p)
			}
			seen[p] = true
		}
		if len(out) > StreamPullCap {
			t.Fatalf("seed %d: %d pulls exceed the cap", seed, len(out))
		}
	}
}

func TestPropertyNewestIsAnOrderedCopy(t *testing.T) {
	for seed := int64(0); seed < propertyRuns; seed++ {
		r := rand.New(rand.NewSource(seed))
		in := randSamples(r, "g", "a")
		before := fmt.Sprint(in)
		limit := r.Intn(6)
		out := newest(in, limit, sampleFinished)
		if fmt.Sprint(in) != before {
			t.Fatalf("seed %d: input mutated", seed)
		}
		if limit > 0 && len(out) > limit || limit == 0 && len(out) != len(in) {
			t.Fatalf("seed %d: len %d for limit %d of %d", seed, len(out), limit, len(in))
		}
		if !slices.IsSortedFunc(out, func(a, b Sample) int { return a.FinishedAt.Compare(b.FinishedAt) }) {
			t.Fatalf("seed %d: not ordered by finish time", seed)
		}
	}
}
