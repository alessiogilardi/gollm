package metrics

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestCounters(t *testing.T) {
	r := New()
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Latency: 10 * time.Millisecond, PromptTokens: 3, CompletionTokens: 4})
	r.Record(Attempt{Provider: "a", Model: "m", Status: 429, Latency: 30 * time.Millisecond})
	r.Record(Attempt{Provider: "a", Model: "m", Error: "timeout", Latency: 20 * time.Millisecond})
	r.Cooldown("a", "m", time.Unix(100, 0))

	s := r.Snapshot()
	if len(s.Targets) != 1 {
		t.Fatalf("targets = %+v", s.Targets)
	}
	got := s.Targets[0]
	if got.Requests != 3 || got.Errors != 2 || got.RateLimited != 1 {
		t.Errorf("counts = %+v", got)
	}
	if got.PromptTokens != 3 || got.CompletionTokens != 4 {
		t.Errorf("tokens = %+v", got)
	}
	if got.LatencyAvgMS != 20 || got.LatencyP95MS != 30 {
		t.Errorf("latency avg=%v p95=%v", got.LatencyAvgMS, got.LatencyP95MS)
	}
	if got.CooldownUntil == nil || !got.CooldownUntil.Equal(time.Unix(100, 0)) {
		t.Errorf("cooldown = %v", got.CooldownUntil)
	}
	if len(s.Recent) != 3 || s.Recent[0].Error != "timeout" {
		t.Errorf("recent must be newest first: %+v", s.Recent)
	}
	if len(s.RateLimits) != 1 {
		t.Errorf("rate limits = %+v", s.RateLimits)
	}
}

func TestWindowsAreBounded(t *testing.T) {
	r := New()
	for i := 1; i <= 250; i++ {
		r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Latency: time.Duration(i) * time.Millisecond})
	}
	s := r.Snapshot()
	if len(s.Recent) != recentSize {
		t.Errorf("recent = %d", len(s.Recent))
	}
	// The window holds the samples 151..250.
	if s.Targets[0].LatencyAvgMS != 200.5 || s.Targets[0].LatencyP95MS != 245 {
		t.Errorf("window = %+v", s.Targets[0])
	}
}

func TestTargetCardinalityIsBounded(t *testing.T) {
	r := New()
	for i := range maxTargets + 50 {
		r.Record(Attempt{Provider: "a", Model: fmt.Sprint(i), Status: 200})
	}
	if n := len(r.Snapshot().Targets); n > maxTargets+1 {
		t.Errorf("targets = %d", n)
	}
}

func TestPrometheus(t *testing.T) {
	r := New()
	r.Record(Attempt{Provider: "a", Model: `m"x\y`, Status: 429, Latency: 1500 * time.Millisecond})
	var b strings.Builder
	r.WritePrometheus(&b)
	for _, want := range []string{
		`# TYPE gollm_requests_total counter`,
		`gollm_requests_total{provider="a",model="m\"x\\y"} 1`,
		`gollm_rate_limited_total{provider="a",model="m\"x\\y"} 1`,
		`gollm_latency_p95_seconds{provider="a",model="m\"x\\y"} 1.5`,
		`gollm_tokens_total{provider="a",model="m\"x\\y",type="prompt"} 0`,
		`# TYPE gollm_client_requests_total counter`,
		`# TYPE gollm_failovers_total counter`,
		`# TYPE gollm_inflight_requests gauge`,
		`gollm_inflight_requests 0`,
	} {
		if !strings.Contains(b.String(), want+"\n") {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
	for _, name := range []string{"gollm_client_requests_total", "gollm_failovers_total", "gollm_inflight_requests"} {
		if !strings.Contains(b.String(), "# HELP "+name+" ") {
			t.Errorf("missing HELP of %s", name)
		}
	}
	if strings.Contains(b.String(), "gollm_usage_coverage_ratio") {
		t.Errorf("coverage without samples:\n%s", b.String())
	}
}

func prometheus(r *Registry) string {
	var b strings.Builder
	r.WritePrometheus(&b)
	return b.String()
}

func TestPrometheusClientRequests(t *testing.T) {
	r := New()
	finish := func(alias string, o Outcome) {
		req := r.Begin(time.Now())
		req.Alias, req.Outcome = alias, o
		r.Finish(req, time.Now())
	}
	finish(`b"`, OutcomeTimeout)
	finish(`b"`, OutcomeSuccess)
	finish(`b"`, OutcomeSuccess)
	finish("", OutcomeRejected)
	r.FailoverStarted("a")
	r.Begin(time.Now())

	out := prometheus(r)
	for _, want := range []string{
		`gollm_client_requests_total{alias="_none",outcome="rejected"} 1
gollm_client_requests_total{alias="b\"",outcome="success"} 2
gollm_client_requests_total{alias="b\"",outcome="timeout"} 1
`,
		`gollm_failovers_total{alias="a"} 1` + "\n",
		"gollm_inflight_requests 1\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestPrometheusCoverage(t *testing.T) {
	r := New()
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, UsageState: "reported"})
	out := prometheus(r)
	if !strings.Contains(out, `gollm_usage_coverage_ratio{stream="json"} 1`+"\n") {
		t.Errorf("missing json coverage in:\n%s", out)
	}
	if strings.Contains(out, `stream="sse"`) {
		t.Errorf("sse has no samples:\n%s", out)
	}
}

func TestAliasCardinalityIsBounded(t *testing.T) {
	r := New()
	for i := range maxAliases + 50 {
		alias := fmt.Sprint(i)
		req := r.Begin(time.Now())
		req.Alias, req.Outcome = alias, OutcomeSuccess
		r.Finish(req, time.Now())
		r.FailoverStarted(alias)
	}
	out := prometheus(r)
	labels := map[string]bool{}
	for _, m := range regexp.MustCompile(`alias="([^"]*)"`).FindAllStringSubmatch(out, -1) {
		labels[m[1]] = true
	}
	if len(labels) != maxAliases+1 || !labels[Overflow] {
		t.Errorf("alias labels = %d, %s present: %v", len(labels), Overflow, labels[Overflow])
	}
	for _, want := range []string{
		`gollm_client_requests_total{alias="_other",outcome="success"} 50`,
		`gollm_failovers_total{alias="_other"} 50`,
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing %q", want)
		}
	}
}

// last_cooldown_until is the latest cooldown recorded, even a shorter one: the
// expiry in force is the router's, in cooldown_until.
func TestMetricsCooldownKeepsLatest(t *testing.T) {
	r := New()
	r.Cooldown("a", "m", time.Unix(200, 0))
	r.Cooldown("a", "m", time.Unix(100, 0))
	got := r.Snapshot().Targets[0].CooldownUntil
	if got == nil || !got.Equal(time.Unix(100, 0)) {
		t.Errorf("cooldown = %v, want the latest one", got)
	}
}
