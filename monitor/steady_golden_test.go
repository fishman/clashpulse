package monitor

import (
	"fmt"
	"sort"
	"testing"
	"time"
)

// ok3 is three completed pulls.
var ok3 = []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}

// summary renders a decision so a table can pin it exactly.
func summary(d Decision) string {
	var keys []string
	for k, v := range d.SpeedStreaks {
		keys = append(keys, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(keys)
	return fmt.Sprintf("switch=%t new=%q reason=%q streaks=%v streams=%d", d.Switch, d.New, d.Reason, keys, len(d.Streams))
}

// TestSteadyGolden pins DecideSteady for the main paths; refactors must keep it green.
func TestSteadyGolden(t *testing.T) {
	policy := steadyPolicy()
	three := testGroup()
	three.Proxies = []string{"alpha", "beta", "gamma"}
	cool := testGroup()
	cool.LastSwitchAt = time.Unix(190, 0)
	coolPolicy := policy
	coolPolicy.Cooldown = time.Minute
	for _, c := range []struct {
		name    string
		policy  Policy
		state   GroupState
		latency []Sample
		streams map[string][]StreamSample
		want    string
	}{
		{"interruption switch", policy, testGroup(), nil,
			map[string][]StreamSample{"alpha": pulls("alpha", StreamSuccess, StreamReset, StreamSuccess, StreamStall, StreamSuccess), "beta": pulls("beta", ok3...)},
			`switch=true new="beta" reason="steadier HTTPS downloads" streaks=[] streams=8`},
		{"healthy one interruption", policy, testGroup(), nil,
			map[string][]StreamSample{"alpha": pulls("alpha", StreamSuccess, StreamReset, StreamSuccess), "beta": pulls("beta", ok3...)},
			`switch=false new="" reason="selected node completes its downloads" streaks=[] streams=0`},
		{"speed first round", policy, testGroup(), nil,
			map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...)},
			`switch=false new="" reason="selected node completes its downloads" streaks=[beta=1] streams=0`},
		{"speed second round", policy, confirmed(testGroup(), "beta"), nil,
			map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...)},
			`switch=true new="beta" reason="faster HTTPS downloads" streaks=[] streams=6`},
		{"speed fastest of two", policy, confirmed(three, "beta", "gamma"), nil,
			map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...), "gamma": speedPulls("gamma", 700, ok3...)},
			`switch=true new="gamma" reason="faster HTTPS downloads" streaks=[] streams=6`},
		{"speed below gain", policy, confirmed(testGroup(), "beta"), nil,
			map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 440, ok3...)},
			`switch=false new="" reason="selected node completes its downloads" streaks=[] streams=0`},
		{"all candidates failed", policy, testGroup(), nil,
			map[string][]StreamSample{"alpha": pulls("alpha", StreamReset, StreamReset, StreamReset), "beta": pulls("beta", StreamSuccess, StreamSuccess, StreamReset)},
			`switch=false new="" reason="all candidates failed" streaks=[] streams=0`},
		{"cooldown", coolPolicy, cool, nil,
			map[string][]StreamSample{"alpha": pulls("alpha", StreamReset, StreamReset, StreamReset), "beta": pulls("beta", ok3...)},
			`switch=false new="" reason="switch cooldown active" streaks=[] streams=0`},
		{"latency timeouts unhealthy", policy, testGroup(), timeoutSamples(policy, "alpha", 5),
			map[string][]StreamSample{"alpha": speedPulls("alpha", 400, StreamSuccess), "beta": speedPulls("beta", 400, ok3...)},
			`switch=true new="beta" reason="steadier HTTPS downloads" streaks=[] streams=4`},
		{"one latency timeout stays", policy, testGroup(), timeoutSamples(policy, "alpha", 1),
			map[string][]StreamSample{"alpha": speedPulls("alpha", 400, StreamSuccess), "beta": speedPulls("beta", 400, ok3...)},
			`switch=false new="" reason="selected node completes its downloads" streaks=[] streams=0`},
		{"no candidate", policy, testGroup(), nil,
			map[string][]StreamSample{"alpha": pulls("alpha", StreamSuccess, StreamReset, StreamReset), "beta": pulls("beta", StreamSuccess, StreamSuccess)},
			`switch=false new="" reason="no materially better candidate" streaks=[] streams=0`},
	} {
		if got := summary(DecideSteady(c.policy, c.state, c.latency, c.streams, time.Unix(200, 0))); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// TestStreamTargetsGolden pins the fair-pull order, the failed-probe filter, and the cap.
func TestStreamTargetsGolden(t *testing.T) {
	policy := DefaultPolicy()
	group := GroupState{Group: "auto", Selected: "sel", Proxies: []string{"sel", "a", "b", "c", "bad"}, ProbeEnabled: true, AutomationEnabled: true}
	history := latencyHistory("auto", map[string]time.Duration{"sel": 10, "a": 300, "b": 100, "c": 200})
	history["auto"]["bad"] = []Sample{{Group: "auto", Proxy: "bad", FinishedAt: time.Unix(2, 0), Outcome: OutcomeTimeout}}
	members := map[string]bool{"sel": true, "a": true, "b": true, "c": true, "bad": true}
	lastPull := map[string]time.Time{"b": time.Unix(50, 0), "c": time.Unix(40, 0)}
	got := fmt.Sprint(streamTargets([]GroupState{group}, history, members, lastPull, policy.WindowSize, 0, false))
	if want := "[sel a c b]"; got != want {
		t.Fatalf("targets = %s, want %s", got, want)
	}
}

func timeoutSamples(policy Policy, proxy string, n int) []Sample {
	samples := make([]Sample, n)
	for i := range samples {
		samples[i] = Sample{Group: "auto", Proxy: proxy, URL: policy.TestURL, FinishedAt: time.Unix(int64(100+i), 0), Outcome: OutcomeTimeout}
	}
	return samples
}

func TestSteadyLatencyTimeoutsOutsideWindowDoNotCount(t *testing.T) {
	policy := steadyPolicy()
	latency := timeoutSamples(policy, "alpha", 5)
	for i := range 5 {
		latency = append(latency, testSample(policy, "auto", "alpha", 50*time.Millisecond, int64(500+i)))
	}
	streams := map[string][]StreamSample{"alpha": speedPulls("alpha", 400, StreamSuccess), "beta": speedPulls("beta", 400, StreamSuccess, StreamSuccess, StreamSuccess)}
	if d := DecideSteady(policy, testGroup(), latency, streams, time.Unix(600, 0)); d.Switch {
		t.Fatalf("timeouts outside the window counted: %+v", d)
	}
}
