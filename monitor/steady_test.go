package monitor

import (
	"testing"
	"time"
)

func steadyPolicy() Policy {
	policy := testPolicy()
	policy.SwitchPolicy = SwitchSteadyStream
	policy.StreamURL = DefaultStreamURL
	policy.StreamInterval = 5 * time.Minute
	return policy
}

func pulls(proxy string, outcomes ...StreamOutcome) []StreamSample {
	samples := make([]StreamSample, len(outcomes))
	for i, outcome := range outcomes {
		samples[i] = StreamSample{Proxy: proxy, URL: DefaultStreamURL, FinishedAt: time.Unix(int64(100+i), 0),
			Bytes: 262144, Duration: time.Second, Outcome: outcome}
	}
	return samples
}

func withThroughput(samples []StreamSample, d time.Duration) []StreamSample {
	for i := range samples {
		samples[i].Duration = d
	}
	return samples
}

func TestDecideSteadyKeepsNodeWithOneInterruption(t *testing.T) {
	policy := steadyPolicy()
	streams := map[string][]StreamSample{
		"alpha": pulls("alpha", StreamSuccess, StreamReset, StreamSuccess, StreamSuccess, StreamSuccess),
		"beta":  pulls("beta", StreamSuccess, StreamSuccess, StreamSuccess, StreamSuccess, StreamSuccess),
	}
	decision := DecideSteady(policy, testGroup(), nil, streams, time.Unix(200, 0))
	if decision.Switch || decision.Reason != ReasonSelectedStreamsHealthy {
		t.Fatalf("decision = %+v, want stay on alpha", decision)
	}
}

func TestDecideSteadySwitchesAwayFromInterruptedNode(t *testing.T) {
	policy := steadyPolicy()
	streams := map[string][]StreamSample{
		"alpha": pulls("alpha", StreamSuccess, StreamReset, StreamSuccess, StreamStall, StreamSuccess),
		"beta":  pulls("beta", StreamSuccess, StreamSuccess, StreamSuccess),
	}
	decision := DecideSteady(policy, testGroup(), nil, streams, time.Unix(200, 0))
	if !decision.Switch || decision.New != "beta" || decision.Reason != ReasonSteadierStream || decision.Group != "auto" {
		t.Fatalf("decision = %+v, want switch to beta", decision)
	}
	if len(decision.Streams) != 8 {
		t.Fatalf("evidence = %d stream samples, want old and new windows (8)", len(decision.Streams))
	}
}

func TestDecideSteadyRequiresCompletedLatestAndEnoughPulls(t *testing.T) {
	policy := steadyPolicy()
	alpha := pulls("alpha", StreamReset, StreamReset, StreamSuccess)
	for name, beta := range map[string][]StreamSample{
		"too few":       pulls("beta", StreamSuccess, StreamSuccess),
		"latest broken": pulls("beta", StreamSuccess, StreamSuccess, StreamSuccess, StreamTruncated),
		"not steadier":  pulls("beta", StreamSuccess, StreamReset, StreamSuccess, StreamTLS, StreamSuccess),
	} {
		decision := DecideSteady(policy, testGroup(), nil, map[string][]StreamSample{"alpha": alpha, "beta": beta}, time.Unix(200, 0))
		if decision.Switch {
			t.Fatalf("%s: switched to %s", name, decision.New)
		}
	}
}

func TestDecideSteadyBreaksTiesByThroughputThenLatency(t *testing.T) {
	policy := steadyPolicy()
	state := testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma"}
	alpha := pulls("alpha", StreamReset, StreamReset, StreamSuccess)
	slow := withThroughput(pulls("beta", StreamSuccess, StreamSuccess, StreamSuccess), 4*time.Second)
	fast := withThroughput(pulls("gamma", StreamSuccess, StreamSuccess, StreamSuccess), time.Second)
	decision := DecideSteady(policy, state, nil, map[string][]StreamSample{"alpha": alpha, "beta": slow, "gamma": fast}, time.Unix(200, 0))
	if decision.New != "gamma" {
		t.Fatalf("throughput tie-break chose %q, want gamma", decision.New)
	}
	equal := withThroughput(pulls("gamma", StreamSuccess, StreamSuccess, StreamSuccess), 4*time.Second)
	latency := []Sample{testSample(policy, "auto", "beta", 300*time.Millisecond, 100), testSample(policy, "auto", "gamma", 90*time.Millisecond, 100)}
	decision = DecideSteady(policy, state, latency, map[string][]StreamSample{"alpha": alpha, "beta": slow, "gamma": equal}, time.Unix(200, 0))
	if decision.New != "gamma" {
		t.Fatalf("latency tie-break chose %q, want gamma", decision.New)
	}
}

func TestDecideSteadyHonorsCommonGuards(t *testing.T) {
	policy := steadyPolicy()
	broken := pulls("alpha", StreamReset, StreamReset, StreamReset)
	good := pulls("beta", StreamSuccess, StreamSuccess, StreamSuccess)
	state := testGroup()
	state.ManualOverride = true
	if d := DecideSteady(policy, state, nil, map[string][]StreamSample{"alpha": broken, "beta": good}, time.Unix(200, 0)); d.Switch || d.Reason != ReasonManualOverride {
		t.Fatalf("manual override: %+v", d)
	}
	state = testGroup()
	state.LastSwitchAt = time.Unix(190, 0)
	policy.Cooldown = time.Minute
	if d := DecideSteady(policy, state, nil, map[string][]StreamSample{"alpha": broken, "beta": good}, time.Unix(200, 0)); d.Switch || d.Reason != ReasonCooldown {
		t.Fatalf("cooldown: %+v", d)
	}
	policy.Cooldown = 0
	allBroken := pulls("beta", StreamSuccess, StreamSuccess, StreamReset)
	if d := DecideSteady(policy, testGroup(), nil, map[string][]StreamSample{"alpha": broken, "beta": allBroken}, time.Unix(200, 0)); d.Switch || d.Reason != ReasonAllCandidatesFailed {
		t.Fatalf("all failed: %+v", d)
	}
}

// The failover rule is the floor under steady_stream: a dead selected node
// must not wait for stream rounds.
func TestDecideUnderSteadyStreamLeavesDeadNodeOnLatency(t *testing.T) {
	policy := steadyPolicy()
	var samples []Sample
	for at := int64(1); at <= 3; at++ {
		samples = append(samples, failedSample(policy, "auto", "alpha", at), testSample(policy, "auto", "beta", 100*time.Millisecond, at))
	}
	decision := Decide(policy, testGroup(), samples, time.Unix(10, 0))
	if !decision.Switch || decision.New != "beta" {
		t.Fatalf("decision = %+v, want failover to beta", decision)
	}
}

func TestSteadyPolicyValidation(t *testing.T) {
	policy := steadyPolicy()
	if err := policy.Validate(); err != nil {
		t.Fatalf("valid steady policy: %v", err)
	}
	for name, mutate := range map[string]func(*Policy){
		"http url":       func(p *Policy) { p.StreamURL = "http://speed.example.com/file" },
		"userinfo":       func(p *Policy) { p.StreamURL = "https://user:pass@speed.example.com/file" },
		"short interval": func(p *Policy) { p.StreamInterval = 3 * time.Minute },
	} {
		p := steadyPolicy()
		mutate(&p)
		if p.Validate() == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestMeasureStreamsUsesWindowAndMedianThroughput(t *testing.T) {
	samples := append(pulls("alpha", StreamReset), withThroughput(pulls("alpha", StreamSuccess, StreamSuccess, StreamSuccess), 2*time.Second)...)
	stats := MeasureStreams("alpha", samples, 3)
	if stats.Samples != 3 || stats.Completed != 3 || stats.MedianThroughput != 131072 {
		t.Fatalf("stats = %+v", stats)
	}
}

// confirmed is a group whose candidate already qualified in the previous round.
func confirmed(state GroupState, candidates ...string) GroupState {
	state.SpeedStreaks = map[string]int{}
	for _, candidate := range candidates {
		state.SpeedStreaks[candidate] = SteadySpeedRounds - 1
	}
	return state
}

// speedPulls builds completed pulls at kbps KiB/s followed by extra outcomes.
func speedPulls(proxy string, kbps int, outcomes ...StreamOutcome) []StreamSample {
	samples := pulls(proxy, outcomes...)
	for i := range samples {
		samples[i].Duration = time.Duration(float64(samples[i].Bytes) / float64(kbps*1024) * float64(time.Second))
	}
	return samples
}

func TestDecideSteadySwitchesOnSpeedGain(t *testing.T) {
	policy := steadyPolicy()
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	for _, test := range []struct {
		name      string
		candidate []StreamSample
		selected  []StreamSample
		want      bool
	}{
		{"+51% three pulls", speedPulls("beta", 526, ok3...), speedPulls("alpha", 348, ok3...), true},
		{"+26% below gain", speedPulls("beta", 440, ok3...), speedPulls("alpha", 348, ok3...), false},
		{"+35% two pulls", speedPulls("beta", 470, StreamSuccess, StreamSuccess), speedPulls("alpha", 348, ok3...), false},
		{"+72% one interruption", speedPulls("beta", 600, StreamSuccess, StreamReset, StreamSuccess, StreamSuccess), speedPulls("alpha", 348, ok3...), false},
		{"selected unmeasured", speedPulls("beta", 600, ok3...), withThroughput(pulls("alpha", ok3...), 0), false},
	} {
		decision := DecideSteady(policy, confirmed(testGroup(), "beta"), nil, map[string][]StreamSample{"alpha": test.selected, "beta": test.candidate}, time.Unix(200, 0))
		if decision.Switch != test.want {
			t.Errorf("%s: decision = %+v, want switch %t", test.name, decision, test.want)
		}
		if test.want && (decision.New != "beta" || decision.Reason != ReasonSteadierSpeed || len(decision.Streams) != 6) {
			t.Errorf("%s: decision = %+v, want speed switch to beta with both windows as evidence", test.name, decision)
		}
	}
}

func TestDecideSteadySpeedPathPicksFastestThenLatencyThenName(t *testing.T) {
	policy := steadyPolicy()
	state := testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma", "delta"}
	state = confirmed(state, "gamma", "delta")
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	streams := map[string][]StreamSample{
		"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...),
		"gamma": speedPulls("gamma", 700, ok3...), "delta": speedPulls("delta", 700, ok3...),
	}
	latency := []Sample{testSample(policy, "auto", "gamma", 300*time.Millisecond, 100), testSample(policy, "auto", "delta", 90*time.Millisecond, 100)}
	if d := DecideSteady(policy, state, latency, streams, time.Unix(200, 0)); d.New != "delta" || d.Reason != ReasonSteadierSpeed {
		t.Fatalf("latency tie-break: %+v", d)
	}
	if d := DecideSteady(policy, state, nil, streams, time.Unix(200, 0)); d.New != "delta" {
		t.Fatalf("name tie-break: %+v", d)
	}
	delete(streams, "delta")
	if d := DecideSteady(policy, state, nil, streams, time.Unix(200, 0)); d.New != "gamma" {
		t.Fatalf("faster candidate not chosen: %+v", d)
	}
}

func TestDecideSteadySpeedPathHonorsCooldown(t *testing.T) {
	policy := steadyPolicy()
	policy.Cooldown = time.Minute
	state := confirmed(testGroup(), "beta")
	state.LastSwitchAt = time.Unix(190, 0)
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	streams := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...)}
	if d := DecideSteady(policy, state, nil, streams, time.Unix(200, 0)); d.Switch || d.Reason != ReasonCooldown {
		t.Fatalf("cooldown: %+v", d)
	}
}

func TestPolicyRequiresWindowForSteadySpeedPulls(t *testing.T) {
	policy := steadyPolicy()
	policy.WindowSize = SteadyMinCompletedPulls - 1
	policy.MaxFailures, policy.ConsecutiveBadSamples, policy.MinCandidateSamples = 1, 1, 2
	if err := policy.Validate(); err == nil {
		t.Fatal("steady_stream window too small for the speed path accepted")
	}
	policy.SwitchPolicy = SwitchFailover
	if err := policy.Validate(); err != nil {
		t.Fatalf("window rule leaked into %s: %v", policy.SwitchPolicy, err)
	}
}

func TestDecideSteadySpeedStreakIsPerCandidate(t *testing.T) {
	policy := steadyPolicy()
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	state := testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma"}
	streams := func(beta, gamma int) map[string][]StreamSample {
		return map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", beta, ok3...), "gamma": speedPulls("gamma", gamma, ok3...)}
	}
	round := func(state GroupState, in map[string][]StreamSample) (GroupState, Decision) {
		d := DecideSteady(policy, state, nil, in, time.Unix(200, 0))
		state.SpeedStreaks = d.SpeedStreaks
		return state, d
	}
	// One round: both qualify, neither switches.
	state, d := round(state, streams(526, 600))
	if d.Switch || d.SpeedStreaks["beta"] != 1 || d.SpeedStreaks["gamma"] != 1 {
		t.Fatalf("round 1: %+v", d)
	}
	// Gamma drops out: only its own streak resets, beta's builds and wins.
	if next, d := round(state, streams(526, 400)); !d.Switch || d.New != "beta" || d.Reason != ReasonSteadierSpeed {
		t.Fatalf("round 2 (gamma out): %+v (next %+v)", d, next.SpeedStreaks)
	}
	if _, d := round(state, streams(400, 400)); d.Switch || len(d.SpeedStreaks) != 0 {
		t.Fatalf("both out: %+v", d)
	}
	// Alternating: beta alone, then gamma alone (beta resets), then both:
	// gamma has two rounds in a row, beta only one.
	state = testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma"}
	state, d = round(state, streams(526, 400))
	if d.Switch || d.SpeedStreaks["beta"] != 1 {
		t.Fatalf("beta-only round: %+v", d)
	}
	state, d = round(state, streams(400, 600))
	if d.Switch || d.SpeedStreaks["beta"] != 0 || d.SpeedStreaks["gamma"] != 1 {
		t.Fatalf("gamma-only round: %+v", d)
	}
	if _, d = round(state, streams(526, 600)); !d.Switch || d.New != "gamma" {
		t.Fatalf("both round: %+v", d)
	}
}

func TestDecideSteadySpeedNeedsConsecutiveRounds(t *testing.T) {
	policy := steadyPolicy()
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	fast := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...)}
	slow := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 440, ok3...)}
	round := func(state GroupState, streams map[string][]StreamSample) (GroupState, Decision) {
		d := DecideSteady(policy, state, nil, streams, time.Unix(200, 0))
		state.SpeedStreaks = d.SpeedStreaks
		return state, d
	}
	// One qualifying round is not enough; the second switches.
	state, d := round(testGroup(), fast)
	if d.Switch || d.SpeedStreaks["beta"] != 1 {
		t.Fatalf("first round: %+v", d)
	}
	if _, d = round(state, fast); !d.Switch || d.New != "beta" || d.Reason != ReasonSteadierSpeed {
		t.Fatalf("second round: %+v", d)
	}
	// A round where the gain falls below 30% resets the streak.
	state, _ = round(testGroup(), fast)
	state, d = round(state, slow)
	if d.Switch || len(d.SpeedStreaks) != 0 {
		t.Fatalf("broken round: %+v", d)
	}
	if _, d = round(state, fast); d.Switch || d.SpeedStreaks["beta"] != 1 {
		t.Fatalf("after reset the next qualifying round switched: %+v", d)
	}
}

// Nodes with different pull counts are compared over the same recent window.
func TestDecideSteadySpeedComparesOverTheSameWindow(t *testing.T) {
	policy := steadyPolicy()
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	older := speedPulls("alpha", 800, ok3...)
	newer := speedPulls("alpha", 300, StreamSuccess, StreamSuccess)
	for i := range newer {
		newer[i].FinishedAt = time.Unix(int64(300+i), 0)
	}
	// Selected: five pulls, the latest three at [800, 300, 300] KB/s (median 300).
	selected := append(older, newer...)
	candidate := speedPulls("beta", 520, ok3...)
	state := confirmed(testGroup(), "beta")
	d := DecideSteady(policy, state, nil, map[string][]StreamSample{"alpha": selected, "beta": candidate}, time.Unix(400, 0))
	if !d.Switch || d.New != "beta" {
		t.Fatalf("520 KB/s vs the same three-pull window (300 KB/s) did not switch: %+v", d)
	}
	// Over its whole five pulls the selected median is 800: the old comparison
	// would have refused. Now make the latest three fast: no switch.
	fastLate := append(speedPulls("alpha", 300, StreamSuccess, StreamSuccess), speedPulls("alpha", 800, ok3...)...)
	for i := range fastLate {
		fastLate[i].FinishedAt = time.Unix(int64(100+i), 0)
	}
	if d = DecideSteady(policy, state, nil, map[string][]StreamSample{"alpha": fastLate, "beta": candidate}, time.Unix(400, 0)); d.Switch {
		t.Fatalf("switched against a recently faster selected node: %+v", d)
	}
}
