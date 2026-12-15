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
func confirmed(state GroupState, candidate string) GroupState {
	state.SpeedCandidate, state.SpeedRounds = candidate, SteadySpeedRounds-1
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
	state.SpeedCandidate, state.SpeedRounds = "delta", 1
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
	state.SpeedCandidate = "gamma"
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

func TestDecideSteadySpeedNeedsConsecutiveRounds(t *testing.T) {
	policy := steadyPolicy()
	ok3 := []StreamOutcome{StreamSuccess, StreamSuccess, StreamSuccess}
	fast := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 526, ok3...)}
	slow := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": speedPulls("beta", 440, ok3...)}
	round := func(state GroupState, streams map[string][]StreamSample) (GroupState, Decision) {
		d := DecideSteady(policy, state, nil, streams, time.Unix(200, 0))
		state.SpeedCandidate, state.SpeedRounds = d.SpeedCandidate, d.SpeedRounds
		return state, d
	}
	// One qualifying round is not enough; the second switches.
	state, d := round(testGroup(), fast)
	if d.Switch || d.SpeedCandidate != "beta" || d.SpeedRounds != 1 {
		t.Fatalf("first round: %+v", d)
	}
	if _, d = round(state, fast); !d.Switch || d.New != "beta" || d.Reason != ReasonSteadierSpeed {
		t.Fatalf("second round: %+v", d)
	}
	// A round where the gain falls below 30% resets the streak.
	state, _ = round(testGroup(), fast)
	state, d = round(state, slow)
	if d.Switch || d.SpeedCandidate != "" || d.SpeedRounds != 0 {
		t.Fatalf("broken round: %+v", d)
	}
	if _, d = round(state, fast); d.Switch || d.SpeedRounds != 1 {
		t.Fatalf("after reset the next qualifying round switched: %+v", d)
	}
	// A different candidate does not inherit the streak.
	state = testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma"}
	state.SpeedCandidate, state.SpeedRounds = "beta", 1
	other := map[string][]StreamSample{"alpha": speedPulls("alpha", 348, ok3...), "beta": slow["beta"], "gamma": speedPulls("gamma", 600, ok3...)}
	if d = DecideSteady(policy, state, nil, other, time.Unix(200, 0)); d.Switch || d.SpeedCandidate != "gamma" || d.SpeedRounds != 1 {
		t.Fatalf("new candidate: %+v", d)
	}
}

func timeoutSamples(policy Policy, proxy string, n int) []Sample {
	samples := make([]Sample, n)
	for i := range samples {
		samples[i] = Sample{Group: "auto", Proxy: proxy, URL: policy.TestURL, FinishedAt: time.Unix(int64(100+i), 0), Outcome: OutcomeTimeout}
	}
	return samples
}

func TestDecideSteadyCountsLatencyTimeoutsTowardMaxFailures(t *testing.T) {
	policy := steadyPolicy()
	good := speedPulls("beta", 400, StreamSuccess, StreamSuccess, StreamSuccess)
	// All five latency probes timed out although one download completed.
	streams := map[string][]StreamSample{"alpha": speedPulls("alpha", 400, StreamSuccess), "beta": good}
	d := DecideSteady(policy, testGroup(), timeoutSamples(policy, "alpha", 5), streams, time.Unix(200, 0))
	if !d.Switch || d.New != "beta" || d.Reason != ReasonSteadierStream {
		t.Fatalf("5 timeouts + 1 completed download: %+v", d)
	}
	// One timeout stays under MaxFailures.
	d = DecideSteady(policy, testGroup(), timeoutSamples(policy, "alpha", 1), streams, time.Unix(200, 0))
	if d.Switch || d.Reason != ReasonSelectedStreamsHealthy {
		t.Fatalf("1 timeout + 1 completed download: %+v", d)
	}
	// Timeouts older than the window do not count.
	old := timeoutSamples(policy, "alpha", 5)
	recentOK := []Sample{testSample(policy, "auto", "alpha", 50*time.Millisecond, 500), testSample(policy, "auto", "alpha", 50*time.Millisecond, 501), testSample(policy, "auto", "alpha", 50*time.Millisecond, 502), testSample(policy, "auto", "alpha", 50*time.Millisecond, 503), testSample(policy, "auto", "alpha", 50*time.Millisecond, 504)}
	if d = DecideSteady(policy, testGroup(), append(old, recentOK...), streams, time.Unix(600, 0)); d.Switch {
		t.Fatalf("timeouts outside the window counted: %+v", d)
	}
}
