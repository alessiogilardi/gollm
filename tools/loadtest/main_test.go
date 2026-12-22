package main

import (
	"testing"
	"time"
)

func TestPercentile(t *testing.T) {
	s := []time.Duration{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if percentile(s, 0.95) != 10 || percentile(s, 0.5) != 5 {
		t.Fail()
	}
	if got := percentile(nil, 0.95); got != 0 {
		t.Errorf("empty = %v, want 0", got)
	}
}

func TestSummarize(t *testing.T) {
	ms := time.Millisecond
	got := summarize([]sample{{3 * ms, 4 * ms, 9 * ms}, {1 * ms, 2 * ms, 5 * ms}})
	want := timings{
		HeaderMS:    quantiles{P50: 1, P95: 3, P99: 3},
		FirstByteMS: quantiles{P50: 2, P95: 4, P99: 4},
		TotalMS:     quantiles{P50: 5, P95: 9, P99: 9},
	}
	if got != want {
		t.Errorf("summarize = %+v, want %+v", got, want)
	}
}

// The differences are taken pair by pair, not between the two percentiles.
func TestAddedP95(t *testing.T) {
	ms := time.Millisecond
	pairs := []pair{
		{direct: sample{total: 10 * ms}, gateway: sample{total: 11 * ms}},
		{direct: sample{total: 1 * ms}, gateway: sample{total: 8 * ms}},
	}
	if got := addedP95(pairs, func(s sample) time.Duration { return s.total }); got != 7 {
		t.Errorf("addedP95 = %v, want 7", got)
	}
}

func TestClassify(t *testing.T) {
	event := "data: {\"choices\":[]}\n\n"
	done := "data: [DONE]\n\n"
	tests := []struct {
		name, mode, body string
		status           int
		cut              bool // the read of the body failed
		want             outcome
	}{
		{"complete stream", "sse", event + event + event + event + done, 200, false, complete},
		{"missing event", "sse", event + event + event + done, 200, false, incomplete},
		{"missing done", "sse", event + event + event + event, 200, false, incomplete},
		{"cut at half", "sse", event + event, 200, true, interrupted},
		{"cut elsewhere", "sse", event, 200, true, incomplete},
		{"half but ended cleanly", "sse", event + event, 200, false, incomplete},
		{"error status", "sse", event + event, 502, true, incomplete},
		{"truncated event", "sse", "data: {\n\n" + event + event + event + done, 200, false, incomplete},
		{"truncated event, cut", "sse", "data: {\n\n" + event, 200, true, incomplete},
		{"event over two lines", "sse", "data: {\n}\n\n" + event + event + event + done, 200, false, incomplete},
		{"comment line", "sse", ": x\n\n" + event + event + event + event + done, 200, false, incomplete},
		{"other line", "sse", event + event + event + event + "event: x\n\n" + done, 200, false, incomplete},
		{"missing blank line", "sse", event + event + event + "data: {\"choices\":[]}\n" + done, 200, false, incomplete},
		{"done in the middle", "sse", event + event + done + event + event + done, 200, false, incomplete},
		{"complete json", "json", `{"choices":[{}]}`, 200, false, complete},
		{"json without choices", "json", `{}`, 200, false, incomplete},
	}
	for _, tt := range tests {
		if got := classify(tt.mode, tt.status, []byte(tt.body), tt.cut, 4); got != tt.want {
			t.Errorf("%s: classify = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// With no cooldown, every gateway request of a failover scenario must try the
// failing provider first, exactly once; the other scenarios never reach it.
func TestFailoverExercised(t *testing.T) {
	tests := []struct {
		scenario     string
		gateway, bad int64
		want         bool
	}{
		{"fail429", 10, 10, true},
		{"fail429", 10, 9, false},
		{"fail429", 10, 0, false},
		{"fail429", 10, 11, false},
		{"timeout", 10, 10, true},
		{"timeout", 10, 3, false},
		{"ok", 10, 0, true},
		{"ok", 10, 1, false},
		{"interrupt", 10, 0, true},
	}
	for _, tt := range tests {
		if got := failoverExercised(tt.scenario, tt.gateway, tt.bad); got != tt.want {
			t.Errorf("%s, %d gateway requests, %d to /bad/: %v, want %v", tt.scenario, tt.gateway, tt.bad, got, tt.want)
		}
	}
}
