package metrics

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"testing"
	"time"
)

func TestBeginFinish(t *testing.T) {
	r := New()
	start := time.Unix(100, 0)
	req := r.Begin(start)
	hex16 := regexp.MustCompile(`^[0-9a-f]{16}$`)
	if !hex16.MatchString(req.ID) || !req.Time.Equal(start) {
		t.Errorf("request = %+v", req)
	}
	if other := NewID(); other == req.ID || !hex16.MatchString(other) {
		t.Errorf("ids = %q, %q", req.ID, other)
	}
	if n := r.Snapshot().Service.Inflight; n != 1 {
		t.Errorf("inflight = %d", n)
	}

	req.Outcome = OutcomeSuccess
	req.FirstByte = 20 * time.Millisecond
	r.Finish(req, start.Add(50*time.Millisecond))

	s := r.Snapshot()
	if s.Service.Inflight != 0 || s.Service.Outcomes[OutcomeSuccess] != 1 {
		t.Errorf("service = %+v", s.Service)
	}
	if s.Service.Window != 1 || s.Service.P95TotalMS != 50 || s.Service.P95FirstByteMS != 20 {
		t.Errorf("window = %+v", s.Service)
	}
	if len(s.Requests) != 1 || s.Requests[0].ID != req.ID {
		t.Fatalf("requests = %+v", s.Requests)
	}
	got := s.Requests[0]
	if got.DurationMS != 50 || got.FirstByteMS == nil || *got.FirstByteMS != 20 {
		t.Errorf("request = %+v", got)
	}
}

func TestFailoverCounted(t *testing.T) {
	r := New()
	req := r.Begin(time.Now())
	r.FailoverStarted("x")
	if n := r.Snapshot().Service.Failovers; n != 1 {
		t.Errorf("failovers before finish = %d", n)
	}
	r.Finish(req, time.Now())
	if n := r.Snapshot().Service.Failovers; n != 1 {
		t.Errorf("failovers after finish = %d", n)
	}
}

func TestRequestRingBounded(t *testing.T) {
	r := New()
	var last string
	for range 150 {
		req := r.Begin(time.Now())
		last = req.ID
		r.Finish(req, time.Now())
	}
	s := r.Snapshot()
	if len(s.Requests) != 100 || s.EvictedRequests != 50 {
		t.Errorf("requests = %d, evicted = %d", len(s.Requests), s.EvictedRequests)
	}
	if s.Requests[0].ID != last {
		t.Errorf("requests must be newest first")
	}
	if s.Service.Window != 100 {
		t.Errorf("window = %d", s.Service.Window)
	}
}

func TestSnapshotSharesNoData(t *testing.T) {
	r := New()
	req := r.Begin(time.Now())
	req.FirstByte = 7 * time.Millisecond
	req.Attempts = []Attempt{{Seq: 1, Provider: "a"}}
	r.Finish(req, time.Now())
	req.Attempts[0].Provider = "changed"
	*req.FirstByteMS = 99

	s := r.Snapshot()
	s.Requests[0].Attempts[0].Provider = "changed"
	*s.Requests[0].FirstByteMS = 99
	s.Service.Outcomes[req.Outcome] = 99

	got := r.Snapshot()
	if got.Requests[0].Attempts[0].Provider != "a" || *got.Requests[0].FirstByteMS != 7 {
		t.Errorf("request = %+v", got.Requests[0])
	}
	if n := got.Service.Outcomes[req.Outcome]; n != 1 {
		t.Errorf("outcomes = %d", n)
	}
}

func TestCoverage(t *testing.T) {
	r := New()
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, UsageState: "reported"})
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, UsageState: "partial"})
	r.Record(Attempt{Provider: "a", Model: "m", Status: 429, UsageState: "missing"})
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Class: "canceled", UsageState: "reported"})
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Error: "boom", UsageState: "reported"})

	got := r.Snapshot().Service.Coverage
	if got["json"] != (Coverage{Reported: 1, Total: 2}) || got["sse"] != (Coverage{}) {
		t.Errorf("coverage = %+v", got)
	}

	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Stream: true, SSE: true, UsageState: "reported"})
	got = r.Snapshot().Service.Coverage
	if got["sse"] != (Coverage{Reported: 1, Total: 1}) || got["json"].Total != 2 {
		t.Errorf("coverage = %+v", got)
	}

	// The response format decides, not the client's stream flag.
	r.Record(Attempt{Provider: "a", Model: "m", Status: 200, Stream: true, UsageState: "reported"})
	got = r.Snapshot().Service.Coverage
	if got["sse"].Total != 1 || got["json"] != (Coverage{Reported: 2, Total: 3}) {
		t.Errorf("coverage = %+v", got)
	}
}

func TestFirstByteAbsent(t *testing.T) {
	r := New()
	r.Finish(r.Begin(time.Now()), time.Now())
	s := r.Snapshot()
	if s.Requests[0].FirstByteMS != nil {
		t.Errorf("first byte = %v", *s.Requests[0].FirstByteMS)
	}
	if s.Requests[0].Attempts == nil {
		t.Errorf("attempts must encode as [], not null")
	}
	if s.Service.Window != 1 || s.Service.P95FirstByteMS != 0 {
		t.Errorf("service = %+v", s.Service)
	}
	if n := len(r.firstBytes.items); n != 0 {
		t.Errorf("first byte samples = %d", n)
	}
}

func TestRequestContext(t *testing.T) {
	if got := RequestFrom(context.Background()); got != nil {
		t.Errorf("request = %+v", got)
	}
	req := &Request{ID: "x"}
	if got := RequestFrom(WithRequest(context.Background(), req)); got != req {
		t.Errorf("request = %+v", got)
	}
}

func TestClientsAggregate(t *testing.T) {
	r := New()
	finish := func(client string, o Outcome, prompt, completion int64) {
		req := r.Begin(time.Now())
		req.Client, req.Outcome = client, o
		req.PromptTokens, req.CompletionTokens = prompt, completion
		r.Finish(req, time.Now())
	}
	finish("app1", OutcomeSuccess, 3, 4)
	finish("app1", OutcomeSuccess, 1, 1)
	finish("app1", OutcomeTimeout, 0, 0)
	finish("", OutcomeRejected, 0, 0)

	got := r.Snapshot().Clients
	want := []Client{
		{Name: "_default", Requests: 1, Outcomes: map[Outcome]int64{OutcomeRejected: 1}},
		{Name: "app1", Requests: 3, Outcomes: map[Outcome]int64{OutcomeSuccess: 2, OutcomeTimeout: 1},
			PromptTokens: 4, CompletionTokens: 5},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("clients = %+v, want %+v", got, want)
	}
	// The snapshot is a copy.
	got[1].Outcomes[OutcomeSuccess] = 99
	if r.Snapshot().Clients[1].Outcomes[OutcomeSuccess] != 2 {
		t.Error("the snapshot shares the outcome map")
	}
}

func TestClientCardinality(t *testing.T) {
	r := New()
	for i := range maxClients + 10 {
		req := r.Begin(time.Now())
		req.Client, req.Outcome = fmt.Sprint("c", i), OutcomeSuccess
		r.Finish(req, time.Now())
	}
	// The default client still has its own row once the bound is reached.
	req := r.Begin(time.Now())
	req.Outcome = OutcomeSuccess
	r.Finish(req, time.Now())

	clients := r.Snapshot().Clients
	names := map[string]int64{}
	for _, c := range clients {
		names[c.Name] = c.Requests
	}
	if len(clients) != maxClients+2 || names[Overflow] != 10 || names["_default"] != 1 {
		t.Errorf("%d clients, %s = %d, _default = %d", len(clients), Overflow, names[Overflow], names["_default"])
	}
}
