// Package metrics keeps in-memory counters per provider and model.
// Everything is bounded, so memory does not grow with traffic.
package metrics

import (
	"cmp"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	recentSize = 100 // recent attempts and recent 429s kept
	windowSize = 100 // latency samples per target
	maxTargets = 200 // passthrough model names come from clients
	Overflow   = "_other"
)

// Attempt is one call to an upstream target. It never contains keys or content.
type Attempt struct {
	Time             time.Time     `json:"time"`
	Alias            string        `json:"alias,omitempty"`
	Provider         string        `json:"provider"`
	Model            string        `json:"model"`
	Stream           bool          `json:"stream"`
	Status           int           `json:"status"` // 0: no response
	Error            string        `json:"error,omitempty"`
	Latency          time.Duration `json:"-"`
	LatencyMS        int64         `json:"latency_ms"`
	PromptTokens     int64         `json:"prompt_tokens"`
	CompletionTokens int64         `json:"completion_tokens"`
	Seq              int           `json:"seq"` // from 1 within a request
	UpstreamID       string        `json:"upstream_id,omitempty"`
	Class            string        `json:"class,omitempty"` // stable error class
	PromptKnown      bool          `json:"prompt_known"`
	CompletionKnown  bool          `json:"completion_known"`
	UsageState       string        `json:"usage"` // "reported", "partial" or "missing"
	// SSE: the response was a stream of server-sent events. It keys the usage
	// coverage, since a provider can answer JSON to a streaming request.
	SSE bool `json:"-"`
}

// Target is the aggregate of one provider and model.
type Target struct {
	Provider         string     `json:"provider"`
	Model            string     `json:"model"`
	Requests         int64      `json:"requests"`
	Errors           int64      `json:"errors"`
	RateLimited      int64      `json:"rate_limited"`
	PromptTokens     int64      `json:"prompt_tokens"`
	CompletionTokens int64      `json:"completion_tokens"`
	LatencyAvgMS     float64    `json:"latency_avg_ms"`
	LatencyP95MS     float64    `json:"latency_p95_ms"`
	CooldownUntil    *time.Time `json:"last_cooldown_until,omitempty"`

	// The router's cooldown in force, filled in by /stats: the registry leaves
	// these two empty.
	CooldownActive      bool       `json:"cooldown_active"`
	ActiveCooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

// Snapshot is a consistent copy of all the data, newest entries first.
type Snapshot struct {
	Targets    []Target  `json:"targets"`
	Recent     []Attempt `json:"recent"`
	RateLimits []Attempt `json:"rate_limits"`

	Service         Service   `json:"service"`
	Requests        []Request `json:"requests"`
	EvictedRequests int64     `json:"evicted_requests"`
	Clients         []Client  `json:"clients"`
}

type key struct{ provider, model string }

type counters struct {
	Target
	latencies ring[time.Duration]
}

// ring is a fixed-size circular buffer.
type ring[T any] struct {
	items []T
	pos   int // next slot to overwrite once full
}

func (r *ring[T]) add(v T, size int) {
	if len(r.items) < size {
		r.items = append(r.items, v)
		return
	}
	r.items[r.pos] = v
	r.pos = (r.pos + 1) % size
}

func (r *ring[T]) newestFirst() []T {
	out := make([]T, 0, len(r.items))
	out = append(out, r.items[r.pos:]...)
	out = append(out, r.items[:r.pos]...)
	slices.Reverse(out)
	return out
}

// Registry collects the metrics. It is safe for concurrent use.
type Registry struct {
	mu         sync.Mutex
	targets    map[key]*counters
	recent     ring[Attempt]
	rateLimits ring[Attempt]

	// Logical requests.
	requests   ring[Request]
	evicted    int64
	inflight   int64
	admitted   int64 // counted by the server, only published here
	failovers  int64
	outcomes   map[Outcome]int64
	coverage   map[string]Coverage
	durations  ring[time.Duration]
	firstBytes ring[time.Duration]
	aliases    map[string]*aliasCounters
	clients    map[string]*Client
}

// New returns an empty Registry.
func New() *Registry {
	return &Registry{
		targets:  map[key]*counters{},
		outcomes: map[Outcome]int64{},
		coverage: map[string]Coverage{"json": {}, "sse": {}},
		aliases:  map[string]*aliasCounters{},
		clients:  map[string]*Client{},
	}
}

// target must be called with the lock held.
func (r *Registry) target(provider, model string) *counters {
	k := key{provider, model}
	if c, ok := r.targets[k]; ok {
		return c
	}
	if len(r.targets) >= maxTargets && model != Overflow {
		return r.target(provider, Overflow)
	}
	c := &counters{Target: Target{Provider: provider, Model: model}}
	r.targets[k] = c
	return c
}

// Record adds one finished attempt.
func (r *Registry) Record(a Attempt) {
	a.LatencyMS = a.Latency.Milliseconds()

	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.target(a.Provider, a.Model)
	c.Requests++
	if a.Error != "" || a.Status >= 400 {
		c.Errors++
	}
	if a.Status == 429 {
		c.RateLimited++
		r.rateLimits.add(a, recentSize)
	}
	c.PromptTokens += a.PromptTokens
	c.CompletionTokens += a.CompletionTokens
	c.latencies.add(a.Latency, windowSize)
	r.recent.add(a, recentSize)
	r.cover(a)
}

// Cooldown remembers the last cooldown of a target. Like the router, it never
// shortens one.
func (r *Registry) Cooldown(provider, model string, until time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.target(provider, model); c.CooldownUntil == nil || until.After(*c.CooldownUntil) {
		c.CooldownUntil = &until
	}
}

// Snapshot returns a copy of the current data, targets sorted by name.
func (r *Registry) Snapshot() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()

	return Snapshot{
		Targets:    r.targetList(),
		Recent:     r.recent.newestFirst(),
		RateLimits: r.rateLimits.newestFirst(),

		Service:         r.service(),
		Requests:        r.recentRequests(),
		EvictedRequests: r.evicted,
		Clients:         r.clientList(),
	}
}

// targetList returns the targets sorted by name. It must be called with the
// lock held.
func (r *Registry) targetList() []Target {
	out := make([]Target, 0, len(r.targets))
	for _, c := range r.targets {
		t := c.Target
		t.LatencyAvgMS, t.LatencyP95MS = stats(c.latencies.items)
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Target) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.Model, b.Model))
	})
	return out
}

// SetAdmitted publishes how many chat requests are admitted right now.
func (r *Registry) SetAdmitted(n int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.admitted = n
}

// exposition is the data behind one Prometheus scrape.
type exposition struct {
	targets  []Target
	aliases  map[string]aliasCounters
	inflight int64
	admitted int64
	coverage map[string]Coverage
}

// exposition copies what a scrape needs, without the recent requests.
func (r *Registry) exposition() exposition {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := exposition{
		targets:  r.targetList(),
		aliases:  make(map[string]aliasCounters, len(r.aliases)),
		inflight: r.inflight,
		admitted: r.admitted,
		coverage: maps.Clone(r.coverage),
	}
	for name, c := range r.aliases {
		e.aliases[name] = aliasCounters{outcomes: maps.Clone(c.outcomes), failovers: c.failovers}
	}
	return e
}

// stats returns average and 95th percentile (nearest rank) in milliseconds.
func stats(samples []time.Duration) (avg, p95 float64) {
	if len(samples) == 0 {
		return 0, 0
	}
	sorted := slices.Sorted(slices.Values(samples))
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	rank := int(math.Ceil(0.95*float64(len(sorted)))) - 1
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return ms(sum) / float64(len(sorted)), ms(sorted[rank])
}

var escapeLabel = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// WritePrometheus writes the metrics in the Prometheus text format.
func (r *Registry) WritePrometheus(w io.Writer) {
	e := r.exposition()
	targets := e.targets
	aliases := slices.Sorted(maps.Keys(e.aliases))

	header := func(name, kind, help string) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	sample := func(name string, t Target, extraLabel string, v float64) {
		fmt.Fprintf(w, "%s{provider=\"%s\",model=\"%s\"%s} %v\n",
			name, escapeLabel.Replace(t.Provider), escapeLabel.Replace(t.Model), extraLabel, v)
	}
	// metric writes one family with one value per target.
	metric := func(name, kind, help string, value func(Target) float64) {
		header(name, kind, help)
		for _, t := range targets {
			sample(name, t, "", value(t))
		}
	}

	metric("gollm_requests_total", "counter", "Upstream attempts.",
		func(t Target) float64 { return float64(t.Requests) })
	metric("gollm_errors_total", "counter", "Failed upstream attempts.",
		func(t Target) float64 { return float64(t.Errors) })
	metric("gollm_rate_limited_total", "counter", "Upstream 429 responses.",
		func(t Target) float64 { return float64(t.RateLimited) })
	metric("gollm_latency_avg_seconds", "gauge", "Average latency over the last samples.",
		func(t Target) float64 { return t.LatencyAvgMS / 1000 })
	metric("gollm_latency_p95_seconds", "gauge", "95th percentile latency over the last samples.",
		func(t Target) float64 { return t.LatencyP95MS / 1000 })

	header("gollm_tokens_total", "counter", "Tokens reported by the providers.")
	for _, t := range targets {
		sample("gollm_tokens_total", t, `,type="prompt"`, float64(t.PromptTokens))
		sample("gollm_tokens_total", t, `,type="completion"`, float64(t.CompletionTokens))
	}

	header("gollm_cooldown_until_timestamp_seconds", "gauge", "Furthest cooldown expiry recorded.")
	for _, t := range targets {
		if t.CooldownUntil != nil {
			sample("gollm_cooldown_until_timestamp_seconds", t, "", float64(t.CooldownUntil.Unix()))
		}
	}

	header("gollm_client_requests_total", "counter", "Finished client requests.")
	for _, a := range aliases {
		outcomes := e.aliases[a].outcomes
		for _, o := range slices.Sorted(maps.Keys(outcomes)) {
			fmt.Fprintf(w, "gollm_client_requests_total{alias=\"%s\",outcome=\"%s\"} %d\n",
				escapeLabel.Replace(a), escapeLabel.Replace(string(o)), outcomes[o])
		}
	}
	header("gollm_failovers_total", "counter", "Client requests that moved on to a second target.")
	for _, a := range aliases {
		if n := e.aliases[a].failovers; n > 0 {
			fmt.Fprintf(w, "gollm_failovers_total{alias=\"%s\"} %d\n", escapeLabel.Replace(a), n)
		}
	}
	header("gollm_inflight_requests", "gauge", "Client requests in progress.")
	fmt.Fprintf(w, "gollm_inflight_requests %d\n", e.inflight)
	header("gollm_admitted_requests", "gauge", "Chat requests admitted and in progress.")
	fmt.Fprintf(w, "gollm_admitted_requests %d\n", e.admitted)

	if e.coverage["json"].Total+e.coverage["sse"].Total == 0 {
		return
	}
	header("gollm_usage_coverage_ratio", "gauge", "Share of completed responses that reported their usage.")
	for _, stream := range []string{"json", "sse"} {
		if c := e.coverage[stream]; c.Total > 0 {
			fmt.Fprintf(w, "gollm_usage_coverage_ratio{stream=\"%s\"} %v\n", stream, float64(c.Reported)/float64(c.Total))
		}
	}
}
