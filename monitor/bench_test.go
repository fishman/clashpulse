package monitor

import (
	"math/rand"
	"testing"
	"time"
)

func benchInputs(nodes int) (Policy, GroupState, []Sample, map[string][]StreamSample) {
	r := rand.New(rand.NewSource(1))
	policy := DefaultPolicy()
	policy.SwitchPolicy = SwitchSteadyStream
	state := GroupState{Group: "g", ProbeEnabled: true, AutomationEnabled: true}
	var latency []Sample
	streams := map[string][]StreamSample{}
	for i := range nodes {
		name := string(rune('a'+i%26)) + string(rune('0'+i/26))
		state.Proxies = append(state.Proxies, name)
		latency = append(latency, randSamples(r, "g", name)...)
		streams[name] = randStreams(r, name)
	}
	state.Selected = state.Proxies[0]
	return policy, state, latency, streams
}

func BenchmarkDecideSteady(b *testing.B) {
	policy, state, latency, streams := benchInputs(200)
	now := time.Unix(1000, 0)
	b.ReportAllocs()
	for b.Loop() {
		DecideSteady(policy, state, latency, streams, now)
	}
}

func BenchmarkDecide(b *testing.B) {
	policy, state, latency, _ := benchInputs(200)
	policy.SwitchPolicy = SwitchLowestLatency
	now := time.Unix(1000, 0)
	b.ReportAllocs()
	for b.Loop() {
		Decide(policy, state, latency, now)
	}
}
