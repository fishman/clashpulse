package monitor

import (
	"testing"
	"time"
)

var phaseNow = time.Unix(1000, 0)

// phaseRuntime is a group with alpha selected, beta and gamma as candidates, and
// each node's latency in ms probed three times.
func phaseRuntime(policy Policy, alpha, beta, gamma int) *groupRuntime {
	state := testGroup()
	state.Proxies = []string{"alpha", "beta", "gamma"}
	history := map[string][]Sample{}
	for proxy, ms := range map[string]int{"alpha": alpha, "beta": beta, "gamma": gamma} {
		for i := range 3 {
			history[proxy] = append(history[proxy], testSample(policy, "auto", proxy, time.Duration(ms)*time.Millisecond, int64(100+i)))
		}
	}
	return &groupRuntime{state: state, history: history}
}

var phaseMembers = map[string]bool{"alpha": true, "beta": true, "gamma": true}

func phasePulls(streams map[string][]StreamSample, proxy string, kbps, n int) {
	streams[proxy] = speedPulls(proxy, kbps, make([]StreamOutcome, n)...)
	for i := range streams[proxy] {
		streams[proxy][i].Outcome = StreamSuccess
	}
}

func TestSteadyLatencyDecidesUntilDownloadsExist(t *testing.T) {
	policy := steadyPolicy()
	r := phaseRuntime(policy, 400, 100, 500)
	d, ok := r.latencyRound(policy, map[string][]StreamSample{}, phaseMembers, phaseNow)
	if !ok || !d.Switch || d.New != "beta" || d.Reason != ReasonSwitchCandidate {
		t.Fatalf("no downloads: %+v ok=%t", d, ok)
	}
	// One node short of MinCandidateSamples keeps latency in charge.
	streams := map[string][]StreamSample{}
	phasePulls(streams, "alpha", 400, 3)
	phasePulls(streams, "beta", 400, 3)
	phasePulls(streams, "gamma", 400, 2)
	if _, ok := phaseRuntime(policy, 400, 100, 500).latencyRound(policy, streams, phaseMembers, phaseNow); !ok {
		t.Fatal("latency stopped deciding while a candidate lacked pulls")
	}
}

func TestSteadyDownloadsDecideOnceEveryNodeHasPulls(t *testing.T) {
	policy := steadyPolicy()
	streams := map[string][]StreamSample{}
	for _, p := range []string{"alpha", "beta", "gamma"} {
		phasePulls(streams, p, 400, 3)
	}
	r := phaseRuntime(policy, 400, 100, 500)
	if d, ok := r.latencyRound(policy, streams, phaseMembers, phaseNow); ok {
		t.Fatalf("latency switched although downloads decide: %+v", d)
	}
	if d, ok := r.streamRound(policy, streams, phaseMembers, phaseNow); !ok || d.Switch {
		t.Fatalf("equal speeds switched: %+v ok=%t", d, ok)
	}
	// Downloads are not consulted while a node lacks pulls.
	phasePulls(streams, "gamma", 400, 1)
	if _, ok := r.streamRound(policy, streams, phaseMembers, phaseNow); ok {
		t.Fatal("download rules decided with a candidate lacking pulls")
	}
}

func TestSteadyCooldownBlocksBothModes(t *testing.T) {
	policy := steadyPolicy()
	policy.Cooldown = time.Minute
	r := phaseRuntime(policy, 400, 100, 500)
	r.state.LastSwitchAt = phaseNow.Add(-10 * time.Second)
	if d, ok := r.latencyRound(policy, map[string][]StreamSample{}, phaseMembers, phaseNow); !ok || d.Switch || d.Reason != ReasonCooldown {
		t.Fatalf("latency under cooldown: %+v", d)
	}
	streams := map[string][]StreamSample{}
	phasePulls(streams, "alpha", 348, 3)
	phasePulls(streams, "beta", 526, 3)
	phasePulls(streams, "gamma", 348, 3)
	if d, ok := r.streamRound(policy, streams, phaseMembers, phaseNow); !ok || d.Switch || d.Reason != ReasonCooldown {
		t.Fatalf("downloads under cooldown: %+v", d)
	}
}

func TestSteadyFirstDownloadSwitchSkipsTheSecondRound(t *testing.T) {
	policy := steadyPolicy()
	streams := map[string][]StreamSample{}
	phasePulls(streams, "alpha", 348, 3)
	phasePulls(streams, "beta", 526, 3)
	phasePulls(streams, "gamma", 348, 3)
	r := phaseRuntime(policy, 400, 400, 400)
	if d, ok := r.streamRound(policy, streams, phaseMembers, phaseNow); !ok || !d.Switch || d.New != "beta" || d.Reason != ReasonSteadierSpeed {
		t.Fatalf("first download decision: %+v", d)
	}
	// Later speed switches keep the two-round rule.
	r.state.LastSwitchAt = time.Time{}
	r.awaitNew = ""
	if d, _ := r.streamRound(policy, streams, phaseMembers, phaseNow); d.Switch {
		t.Fatalf("second download switch skipped the streak: %+v", d)
	}
	if d, _ := r.streamRound(policy, streams, phaseMembers, phaseNow); !d.Switch || d.New != "beta" {
		t.Fatalf("streak did not complete: %+v", d)
	}
}

func TestSteadyWaitsForPullsOnTheNewNode(t *testing.T) {
	policy := steadyPolicy()
	r := phaseRuntime(policy, 400, 100, 500)
	streams := map[string][]StreamSample{}
	if d, ok := r.latencyRound(policy, streams, phaseMembers, phaseNow); !ok || !d.Switch || d.New != "beta" {
		t.Fatalf("setup switch: %+v", d)
	}
	// The app applied the switch; the cooldown has passed. Latency now favours alpha.
	r.state.Selected = "beta"
	r.history = phaseRuntime(policy, 100, 400, 500).history
	phasePulls(streams, "beta", 400, 2)
	if d, ok := r.latencyRound(policy, streams, phaseMembers, phaseNow); ok {
		t.Fatalf("switched again before the new node had %d pulls: %+v", policy.MinCandidateSamples, d)
	}
	phasePulls(streams, "beta", 400, 3)
	if d, ok := r.latencyRound(policy, streams, phaseMembers, phaseNow); !ok || !d.Switch || d.New != "alpha" {
		t.Fatalf("decisions did not resume: %+v ok=%t", d, ok)
	}
}
