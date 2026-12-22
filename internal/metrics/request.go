package metrics

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"
)

// Outcome is how a logical request ended.
type Outcome string

// The possible outcomes of a request.
const (
	OutcomeSuccess       Outcome = "success"
	OutcomeRejected      Outcome = "rejected"
	OutcomeUpstreamError Outcome = "upstream_error"
	OutcomeTimeout       Outcome = "timeout"
	OutcomeCanceled      Outcome = "canceled"
	OutcomeInterrupted   Outcome = "interrupted"
)

// Alias labels of the requests that have no configured alias, and the bound on
// the number of labels. Beyond it, new aliases are counted as overflow.
const (
	aliasPassthrough = "_passthrough" // a provider/model name, set by the proxy
	aliasNone        = "_none"        // rejected before the alias was known
	maxAliases       = 200
)

// aliasCounters are the logical requests of one alias label.
type aliasCounters struct {
	outcomes  map[Outcome]int64
	failovers int64
}

// alias must be called with the lock held.
func (r *Registry) alias(name string) *aliasCounters {
	if name == "" {
		name = aliasNone
	}
	if c, ok := r.aliases[name]; ok {
		return c
	}
	if len(r.aliases) >= maxAliases && name != Overflow {
		return r.alias(Overflow)
	}
	c := &aliasCounters{outcomes: map[Outcome]int64{}}
	r.aliases[name] = c
	return c
}

// Client rows: the requests without a client name (the gateway key, or no key
// configured) and the bound on the named rows. Beyond it, names are counted as
// overflow.
const (
	clientDefault = "_default"
	maxClients    = 50
)

// Client is the aggregate of the logical requests of one client.
type Client struct {
	Name             string            `json:"name"`
	Requests         int64             `json:"requests"`
	Outcomes         map[Outcome]int64 `json:"outcomes"`
	PromptTokens     int64             `json:"prompt_tokens"`
	CompletionTokens int64             `json:"completion_tokens"`
}

// client must be called with the lock held.
func (r *Registry) client(name string) *Client {
	if name == "" {
		name = clientDefault
	}
	if c, ok := r.clients[name]; ok {
		return c
	}
	// The default and overflow rows do not take one of the named slots.
	named := len(r.clients)
	for _, reserved := range []string{clientDefault, Overflow} {
		if _, ok := r.clients[reserved]; ok {
			named--
		}
	}
	if named >= maxClients && name != clientDefault && name != Overflow {
		return r.client(Overflow)
	}
	c := &Client{Name: name, Outcomes: map[Outcome]int64{}}
	r.clients[name] = c
	return c
}

// clientList returns copies of the client rows sorted by name. It must be
// called with the lock held.
func (r *Registry) clientList() []Client {
	out := make([]Client, 0, len(r.clients))
	for _, c := range r.clients {
		cp := *c
		cp.Outcomes = maps.Clone(c.Outcomes)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b Client) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Request is one logical client request and its upstream attempts. It never
// contains keys or content. The goroutine serving the request owns it until
// Finish; the Registry keeps its own copy.
type Request struct {
	ID               string        `json:"id"`
	Time             time.Time     `json:"time"`
	Alias            string        `json:"alias,omitempty"`
	Client           string        `json:"client,omitempty"`
	Stream           bool          `json:"stream"`
	Outcome          Outcome       `json:"outcome"`
	Reason           string        `json:"reason,omitempty"` // error code of a local rejection, e.g. model_not_found
	Status           int           `json:"status"`
	Duration         time.Duration `json:"-"`
	DurationMS       int64         `json:"duration_ms"`
	FirstByte        time.Duration `json:"-"`             // 0: no byte written to the client
	FirstByteMS      *int64        `json:"first_byte_ms"` // nil: no byte written to the client
	PromptTokens     int64         `json:"prompt_tokens"`
	CompletionTokens int64         `json:"completion_tokens"`
	UsagePartial     bool          `json:"usage_partial"`
	Attempts         []Attempt     `json:"attempts"`
}

// clone returns a copy that shares no memory with r. Attempts is never nil,
// so that it encodes as a JSON array.
func (r Request) clone() Request {
	r.Attempts = append([]Attempt{}, r.Attempts...)
	if r.FirstByteMS != nil {
		ms := *r.FirstByteMS
		r.FirstByteMS = &ms
	}
	return r
}

// Coverage counts the completed responses that reported their usage.
type Coverage struct {
	Reported int64 `json:"reported"`
	Total    int64 `json:"total"`
}

// Service is the aggregate of the logical requests.
type Service struct {
	Inflight       int64               `json:"inflight"`
	Outcomes       map[Outcome]int64   `json:"outcomes"`
	Failovers      int64               `json:"failovers"`
	P95TotalMS     float64             `json:"p95_total_ms"`
	P95FirstByteMS float64             `json:"p95_first_byte_ms"`
	Window         int                 `json:"window"`         // samples behind P95TotalMS
	Coverage       map[string]Coverage `json:"usage_coverage"` // keys "json", "sse"
}

// NewID returns a random request ID of 16 hex characters.
func NewID() string {
	var b [8]byte
	rand.Read(b[:]) // never fails: it crashes the program instead
	return hex.EncodeToString(b[:])
}

// Begin starts a logical request. Every Begin needs one Finish.
func (r *Registry) Begin(now time.Time) *Request {
	req := &Request{ID: NewID(), Time: now}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inflight++
	return req
}

// Finish fills the durations of req and accounts for it.
func (r *Registry) Finish(req *Request, now time.Time) {
	req.Duration = now.Sub(req.Time)
	req.DurationMS = req.Duration.Milliseconds()
	req.FirstByteMS = nil
	if req.FirstByte > 0 {
		ms := req.FirstByte.Milliseconds()
		req.FirstByteMS = &ms
	}
	stored := req.clone()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.inflight--
	r.outcomes[req.Outcome]++
	r.alias(req.Alias).outcomes[req.Outcome]++
	c := r.client(req.Client)
	c.Requests++
	c.Outcomes[req.Outcome]++
	c.PromptTokens += req.PromptTokens
	c.CompletionTokens += req.CompletionTokens
	r.durations.add(req.Duration, windowSize)
	if req.FirstByte > 0 {
		r.firstBytes.add(req.FirstByte, windowSize)
	}
	if len(r.requests.items) == recentSize {
		r.evicted++
	}
	r.requests.add(stored, recentSize)
}

// FailoverStarted counts a request that moves on to a second target. It is
// called when that attempt starts, so a request still in progress counts.
func (r *Registry) FailoverStarted(alias string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failovers++
	r.alias(alias).failovers++
}

// cover counts a completed response in the usage coverage. It must be called
// with the lock held.
func (r *Registry) cover(a Attempt) {
	if a.Status < 200 || a.Status >= 300 || a.Error != "" || a.Class == "canceled" {
		return
	}
	mode := "json"
	if a.SSE {
		mode = "sse"
	}
	c := r.coverage[mode]
	c.Total++
	if a.UsageState == "reported" {
		c.Reported++
	}
	r.coverage[mode] = c
}

// service must be called with the lock held.
func (r *Registry) service() Service {
	_, total := stats(r.durations.items)
	_, firstByte := stats(r.firstBytes.items)
	return Service{
		Inflight:       r.inflight,
		Outcomes:       maps.Clone(r.outcomes),
		Failovers:      r.failovers,
		P95TotalMS:     total,
		P95FirstByteMS: firstByte,
		Window:         len(r.durations.items),
		Coverage:       maps.Clone(r.coverage),
	}
}

// recentRequests returns copies, newest first. It must be called with the lock
// held.
func (r *Registry) recentRequests() []Request {
	out := r.requests.newestFirst()
	for i := range out {
		out[i] = out[i].clone()
	}
	return out
}

type requestKey struct{}

// WithRequest returns a context carrying req.
func WithRequest(ctx context.Context, req *Request) context.Context {
	return context.WithValue(ctx, requestKey{}, req)
}

// RequestFrom returns the request carried by ctx, or nil.
func RequestFrom(ctx context.Context) *Request {
	req, _ := ctx.Value(requestKey{}).(*Request)
	return req
}
