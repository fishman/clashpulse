package monitor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

type recordingStreamer struct {
	mu      sync.Mutex
	pulled  []string
	outcome map[string]StreamOutcome
	block   chan struct{}
}

func (r *recordingStreamer) StreamPull(ctx context.Context, proxy, url string) StreamSample {
	r.mu.Lock()
	r.pulled = append(r.pulled, proxy)
	outcome, ok := r.outcome[proxy]
	r.mu.Unlock()
	if !ok {
		outcome = StreamSuccess
	}
	if r.block != nil {
		select {
		case <-r.block:
		case <-ctx.Done():
			return StreamSample{Proxy: proxy, URL: url, FinishedAt: time.Now(), Outcome: StreamError}
		}
	}
	return StreamSample{Proxy: proxy, URL: url, FinishedAt: time.Now(), Bytes: 262144, Duration: time.Second, Outcome: outcome}
}

func latencyHistory(group string, medians map[string]time.Duration) map[string]map[string][]Sample {
	policy := DefaultPolicy()
	history := map[string][]Sample{}
	for proxy, latency := range medians {
		history[proxy] = []Sample{testSample(policy, group, proxy, latency, 1)}
	}
	return map[string]map[string][]Sample{group: history}
}

func TestStreamTargetsSelectedThenEveryCandidate(t *testing.T) {
	groups := []GroupState{{Group: "auto", Selected: "e", Proxies: []string{"a", "b", "c", "d", "e"}, ProbeEnabled: true, AutomationEnabled: true}}
	history := latencyHistory("auto", map[string]time.Duration{"a": 300, "b": 100, "c": 200, "d": 50, "e": 400})
	members := map[string]bool{"a": true, "b": true, "c": true, "d": true, "e": true}
	got := streamTargets(groups, history, members, nil, 5, 0, false)
	if !slices.Equal(got, []string{"e", "d", "b", "c", "a"}) {
		t.Fatalf("targets = %v", got)
	}
}

func TestStreamTargetsSkipNonMembers(t *testing.T) {
	groups := []GroupState{{Group: "auto", Selected: "a", Proxies: []string{"a", "DIRECT", "nested"}, ProbeEnabled: true, AutomationEnabled: true}}
	history := latencyHistory("auto", map[string]time.Duration{"a": 100, "DIRECT": 1, "nested": 2})
	got := streamTargets(groups, history, map[string]bool{"a": true}, nil, 5, 0, false)
	if !slices.Equal(got, []string{"a"}) {
		t.Fatalf("targets = %v, want only probe-group members", got)
	}
}

func TestStreamRoundDeduplicatesSharedNodes(t *testing.T) {
	groups := []GroupState{
		{Group: "one", Selected: "shared", Proxies: []string{"shared", "x"}, ProbeEnabled: true, AutomationEnabled: true},
		{Group: "two", Selected: "shared", Proxies: []string{"shared", "y"}, ProbeEnabled: true, AutomationEnabled: true},
	}
	history := map[string]map[string][]Sample{}
	for _, g := range []string{"one", "two"} {
		for group, h := range latencyHistory(g, map[string]time.Duration{"shared": 100, "x": 200, "y": 300}) {
			history[group] = h
		}
	}
	got := streamTargets(groups, history, map[string]bool{"shared": true, "x": true, "y": true}, nil, 5, 0, false)
	if !slices.Equal(got, []string{"shared", "x", "y"}) {
		t.Fatalf("targets = %v", got)
	}
}

func TestStreamTargetsCapAtEight(t *testing.T) {
	var groups []GroupState
	members := map[string]bool{}
	history := map[string]map[string][]Sample{}
	for _, g := range []string{"g1", "g2", "g3"} {
		proxies := []string{g + "-sel", g + "-a", g + "-b", g + "-c"}
		groups = append(groups, GroupState{Group: g, Selected: g + "-sel", Proxies: proxies, ProbeEnabled: true, AutomationEnabled: true})
		medians := map[string]time.Duration{}
		for i, p := range proxies {
			members[p] = true
			medians[p] = time.Duration(i+1) * time.Millisecond
		}
		for group, h := range latencyHistory(g, medians) {
			history[group] = h
		}
	}
	got := streamTargets(groups, history, members, nil, 5, 0, false)
	want := []string{"g1-sel", "g2-sel", "g3-sel", "g1-a", "g2-a", "g3-a", "g1-b", "g2-b"}
	if !slices.Equal(got, want) {
		t.Fatalf("round 0 targets = %v, want %v", got, want)
	}
	got = streamTargets(groups, history, members, nil, 5, 1, false)
	want = []string{"g1-sel", "g2-sel", "g3-sel", "g2-a", "g3-a", "g1-a", "g2-b", "g3-b"}
	if !slices.Equal(got, want) {
		t.Fatalf("round 1 targets = %v, want rotation starting at g2: %v", got, want)
	}
}

func steadySchedulerPolicy() Policy {
	policy := DefaultPolicy()
	policy.SwitchPolicy = SwitchSteadyStream
	policy.Interval = time.Hour
	policy.Jitter = 0
	return policy
}

func TestStreamRoundEmitsSteadyDecision(t *testing.T) {
	streamer := &recordingStreamer{outcome: map[string]StreamOutcome{"alpha": StreamReset}}
	batches := make(chan Batch, 16)
	scheduler, err := NewScheduler(steadySchedulerPolicy(), instantProber{}, streamer, func(b Batch) { batches <- b })
	if err != nil {
		t.Fatal(err)
	}
	scheduler.SetStreamMembers([]string{"alpha", "beta"})
	if err := scheduler.SetGroups([]GroupState{{Group: "auto", Selected: "alpha", Proxies: []string{"alpha", "beta"}, ProbeEnabled: true, AutomationEnabled: true}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.After(5 * time.Second)
	for {
		select {
		case batch := <-batches:
			if len(batch.Streams) > 0 {
				if len(batch.Streams) != 2 || len(batch.StreamStability) != 2 {
					t.Fatalf("stream batch = %+v", batch)
				}
				return
			}
		case <-deadline:
			t.Fatal("no stream batch")
		}
	}
}

func TestStreamRoundCancelsOnStop(t *testing.T) {
	streamer := &recordingStreamer{block: make(chan struct{})}
	batches := make(chan Batch, 16)
	scheduler, err := NewScheduler(steadySchedulerPolicy(), instantProber{}, streamer, func(b Batch) { batches <- b })
	if err != nil {
		t.Fatal(err)
	}
	scheduler.SetStreamMembers([]string{"alpha", "beta"})
	_ = scheduler.SetGroups([]GroupState{{Group: "auto", Selected: "alpha", Proxies: []string{"alpha", "beta"}, ProbeEnabled: true, AutomationEnabled: true}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	for start := time.Now(); ; {
		streamer.mu.Lock()
		n := len(streamer.pulled)
		streamer.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Since(start) > 5*time.Second {
			t.Fatal("pull never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return while a pull was blocked")
	}
	for len(batches) > 0 {
		if batch := <-batches; len(batch.Streams) > 0 {
			t.Fatal("cancelled stream round emitted a batch")
		}
	}
}

func TestSteadySchedulerWithoutStreamerDecidesOnLatency(t *testing.T) {
	scheduler, err := NewScheduler(steadySchedulerPolicy(), instantProber{}, nil, func(Batch) {})
	if err != nil {
		t.Fatalf("steady_stream without a streamer rejected: %v", err)
	}
	if err := scheduler.RequestStream(); !errors.Is(err, ErrStreamProbeUnavailable) {
		t.Fatalf("RequestStream = %v", err)
	}
}
func TestRequestStreamRunsAnImmediateRound(t *testing.T) {
	streamer := &recordingStreamer{}
	batches := make(chan Batch, 16)
	policy := steadySchedulerPolicy()
	policy.StreamInterval = time.Hour
	scheduler, err := NewScheduler(policy, instantProber{}, streamer, func(b Batch) { batches <- b })
	if err != nil {
		t.Fatal(err)
	}
	scheduler.SetStreamMembers([]string{"alpha", "beta"})
	if err := scheduler.SetGroups([]GroupState{{Group: "auto", Selected: "alpha", Proxies: []string{"alpha", "beta"}, ProbeEnabled: true, AutomationEnabled: true}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- scheduler.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitStreamBatch := func(what string) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case batch := <-batches:
				if len(batch.Streams) > 0 {
					return
				}
			case <-deadline:
				t.Fatalf("no %s stream batch", what)
			}
		}
	}
	waitStreamBatch("scheduled")
	if err := scheduler.RequestStream(); err != nil {
		t.Fatal(err)
	}
	waitStreamBatch("requested")
	streamer.mu.Lock()
	pulled := slices.Clone(streamer.pulled)
	streamer.mu.Unlock()
	if want := []string{"alpha", "beta", "alpha", "beta"}; !slices.Equal(pulled, want) {
		t.Fatalf("pulled = %v, want %v", pulled, want)
	}
}

func TestRequestStreamWithoutStreamerIsUnavailable(t *testing.T) {
	scheduler, err := NewScheduler(DefaultPolicy(), instantProber{}, nil, func(Batch) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.RequestStream(); !errors.Is(err, ErrStreamProbeUnavailable) {
		t.Fatalf("RequestStream without a streamer = %v", err)
	}
}

// A download probe is a measurement under every policy; only steady_stream
// lets it decide a switch.
func TestRequestStreamMeasuresWithoutDecidingUnderOtherPolicies(t *testing.T) {
	for _, switchPolicy := range []string{SwitchLowestLatency, SwitchFailover} {
		for _, automated := range []bool{false, true} {
			streamer := &recordingStreamer{outcome: map[string]StreamOutcome{"alpha": StreamReset}}
			batches := make(chan Batch, 16)
			policy := DefaultPolicy()
			policy.SwitchPolicy, policy.Interval, policy.Jitter = switchPolicy, time.Hour, 0
			scheduler, err := NewScheduler(policy, instantProber{}, streamer, func(b Batch) { batches <- b })
			if err != nil {
				t.Fatal(err)
			}
			scheduler.SetStreamMembers([]string{"alpha", "beta"})
			if err := scheduler.SetGroups([]GroupState{{Group: "auto", Selected: "alpha", Proxies: []string{"alpha", "beta"}, ProbeEnabled: true, AutomationEnabled: automated}}); err != nil {
				t.Fatal(err)
			}
			if err := scheduler.RequestStream(); err != nil {
				t.Fatalf("%s: %v", switchPolicy, err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- scheduler.Run(ctx) }()
			deadline := time.After(5 * time.Second)
			var got Batch
		wait:
			for {
				select {
				case batch := <-batches:
					if len(batch.Streams) > 0 {
						got = batch
						break wait
					}
				case <-deadline:
					cancel()
					<-done
					t.Fatalf("%s automated=%t: no stream samples", switchPolicy, automated)
				}
			}
			cancel()
			<-done
			if len(got.Decisions) != 0 {
				t.Fatalf("%s automated=%t: stream round decided %+v", switchPolicy, automated, got.Decisions)
			}
		}
	}
}

// Every candidate with a good latest latency probe is pulled; one whose latest
// probe failed is not. With the cap binding, least recently pulled goes first.
func TestStreamTargetsFairPulls(t *testing.T) {
	policy := DefaultPolicy()
	groups := []GroupState{{Group: "auto", Selected: "sel", Proxies: []string{"sel", "a", "b", "c", "d", "bad"}, ProbeEnabled: true, AutomationEnabled: true}}
	history := latencyHistory("auto", map[string]time.Duration{"sel": 10, "a": 400, "b": 300, "c": 200, "d": 100})
	history["auto"]["bad"] = []Sample{testSample(policy, "auto", "bad", 50*time.Millisecond, 1), {Group: "auto", Proxy: "bad", FinishedAt: time.Unix(2, 0), Outcome: OutcomeTimeout}}
	members := map[string]bool{"sel": true, "a": true, "b": true, "c": true, "d": true, "bad": true}
	got := streamTargets(groups, history, members, nil, 5, 0, false)
	if !slices.Equal(got, []string{"sel", "d", "c", "b", "a"}) {
		t.Fatalf("targets = %v, want selected, then all four good candidates, never the failed one", got)
	}
	var many []string
	manyMedians := map[string]time.Duration{"sel": 1}
	manyMembers := map[string]bool{"sel": true}
	for i := range 10 {
		name := fmt.Sprintf("n%02d", i)
		many = append(many, name)
		manyMedians[name] = time.Duration(i+1) * time.Millisecond
		manyMembers[name] = true
	}
	groups = []GroupState{{Group: "auto", Selected: "sel", Proxies: append([]string{"sel"}, many...), ProbeEnabled: true, AutomationEnabled: true}}
	history = latencyHistory("auto", manyMedians)
	lastPull := map[string]time.Time{}
	pulled := map[string]int{}
	for round := range 3 {
		for _, proxy := range streamTargets(groups, history, manyMembers, lastPull, 5, round, false) {
			pulled[proxy]++
			lastPull[proxy] = time.Unix(int64(100+round), 0)
		}
	}
	for _, name := range many {
		if pulled[name] == 0 {
			t.Fatalf("candidate %s starved across rounds: %v", name, pulled)
		}
	}
}
