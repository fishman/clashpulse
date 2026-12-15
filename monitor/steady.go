package monitor

import (
	"sort"
	"time"
)

// DecideSteady leaves a node when its downloads or probes break, or when a
// candidate is clearly faster for SteadySpeedRounds rounds in a row.
func DecideSteady(policy Policy, state GroupState, latency []Sample, streams map[string][]StreamSample, now time.Time) Decision {
	decision := Decision{Group: state.Group, Old: state.Selected, Reason: ReasonInsufficientSamples}
	if reason := guard(policy, state, now); reason != "" {
		decision.Reason = reason
		return decision
	}
	if state.Selected == "" || len(state.Proxies) == 0 {
		return decision
	}
	windows := make(map[string][]StreamSample, len(state.Proxies))
	allFailed, measured := true, 0
	for _, proxy := range state.Proxies {
		window := newest(streams[proxy], policy.WindowSize, streamFinished)
		windows[proxy] = window
		if len(window) > 0 {
			measured++
			allFailed = allFailed && !window[len(window)-1].Completed()
		}
	}
	if measured > 1 && allFailed {
		decision.Reason = ReasonAllCandidatesFailed
		return decision
	}
	selected := MeasureStreams(state.Selected, windows[state.Selected], 0)
	probes := latencyWindows(policy, state, latency)
	medians := make(map[string]time.Duration, len(probes))
	for proxy, window := range probes {
		medians[proxy] = MeasureStability(window, 0).Median
	}
	// Failed probes in the same window count with failed downloads.
	interrupted := selected.Interrupted()
	for _, sample := range probes[state.Selected] {
		if sampleFailed(sample) {
			interrupted++
		}
	}
	if interrupted < policy.MaxFailures {
		qualified := fasterCandidates(state, windows, medians)
		decision.SpeedStreaks = make(map[string]int, len(qualified))
		for _, proxy := range qualified {
			decision.SpeedStreaks[proxy] = state.SpeedStreaks[proxy] + 1
			if decision.SpeedStreaks[proxy] >= SteadySpeedRounds || state.FirstDownload {
				decision.SpeedStreaks = nil
				return steadySwitch(decision, state, windows, latency, proxy, ReasonSteadierSpeed)
			}
		}
		if selected.Samples > 0 {
			decision.Reason = ReasonSelectedStreamsHealthy
		}
		return decision
	}
	stats := make(map[string]StreamStability)
	var eligible []string
	for _, proxy := range state.Proxies {
		window := windows[proxy]
		if proxy == state.Selected || len(window) == 0 || !window[len(window)-1].Completed() {
			continue
		}
		st := MeasureStreams(proxy, window, 0)
		if st.Completed >= policy.MinCandidateSamples && st.Interrupted() < interrupted {
			stats[proxy] = st
			eligible = append(eligible, proxy)
		}
	}
	if len(eligible) == 0 {
		decision.Reason = ReasonNoBetterCandidate
		return decision
	}
	rankStreams(eligible, stats, medians, true)
	return steadySwitch(decision, state, windows, latency, eligible[0], ReasonSteadierStream)
}

// latencyWindows returns each proxy's recent probes in the group.
func latencyWindows(policy Policy, state GroupState, latency []Sample) map[string][]Sample {
	windows := make(map[string][]Sample)
	for _, sample := range latency {
		if sample.Group == state.Group {
			windows[sample.Proxy] = append(windows[sample.Proxy], sample)
		}
	}
	for proxy, samples := range windows {
		windows[proxy] = newest(samples, policy.WindowSize, sampleFinished)
	}
	return windows
}

// rankStreams orders names best first: fewest interruptions (if byFailures),
// then highest median throughput, lowest latency, name.
func rankStreams(names []string, stats map[string]StreamStability, latency map[string]time.Duration, byFailures bool) {
	sort.SliceStable(names, func(i, j int) bool {
		a, b := names[i], names[j]
		if byFailures && stats[a].Interrupted() != stats[b].Interrupted() {
			return stats[a].Interrupted() < stats[b].Interrupted()
		}
		if stats[a].MedianThroughput != stats[b].MedianThroughput {
			return stats[a].MedianThroughput > stats[b].MedianThroughput
		}
		if la, lb := latency[a], latency[b]; la != lb && la > 0 && lb > 0 {
			return la < lb
		}
		return a < b
	})
}

// fasterCandidates lists, best first, uninterrupted nodes whose median beats
// the selected node's by SteadySpeedGainPercent. Both are measured over the
// same number of latest pulls, so unequal pull counts never skew the ratio.
func fasterCandidates(state GroupState, windows map[string][]StreamSample, latency map[string]time.Duration) []string {
	selectedWindow := windows[state.Selected]
	stats := make(map[string]StreamStability)
	var out []string
	for _, proxy := range state.Proxies {
		window := windows[proxy]
		n := min(len(selectedWindow), len(window))
		if proxy == state.Selected || n < SteadyMinCompletedPulls {
			continue
		}
		selected := MeasureStreams(state.Selected, selectedWindow[len(selectedWindow)-n:], 0)
		st := MeasureStreams(proxy, window[len(window)-n:], 0)
		if selected.MedianThroughput > 0 && st.Completed >= SteadyMinCompletedPulls && st.Interrupted() == 0 &&
			st.MedianThroughput*100 >= selected.MedianThroughput*(100+SteadySpeedGainPercent) {
			stats[proxy] = st
			out = append(out, proxy)
		}
	}
	rankStreams(out, stats, latency, false)
	return out
}

func steadySwitch(decision Decision, state GroupState, windows map[string][]StreamSample, latency []Sample, best, reason string) Decision {
	decision.Switch, decision.New, decision.Reason = true, best, reason
	decision.Streams = append(append([]StreamSample(nil), windows[state.Selected]...), windows[best]...)
	for _, sample := range latency {
		if sample.Group == state.Group && (sample.Proxy == state.Selected || sample.Proxy == best) {
			decision.Evidence = append(decision.Evidence, sample)
		}
	}
	return decision
}

func streamFinished(s StreamSample) time.Time { return s.FinishedAt }
func sampleFinished(s Sample) time.Time       { return s.FinishedAt }

// MeasureStreams summarizes the last windowSize pulls (0 = all).
func MeasureStreams(proxy string, samples []StreamSample, windowSize int) StreamStability {
	window := newest(samples, windowSize, streamFinished)
	stats := StreamStability{Proxy: proxy, Samples: len(window)}
	var rates []int64
	for _, sample := range window {
		if sample.Completed() {
			stats.Completed++
			rates = append(rates, sample.Throughput())
		}
	}
	if len(rates) > 0 {
		stats.MedianThroughput = median(rates)
	}
	return stats
}
