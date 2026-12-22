package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/alessiogilardi/gollm/internal/config"
	"github.com/alessiogilardi/gollm/internal/metrics"
	"github.com/alessiogilardi/gollm/internal/router"
)

const okBody = `{"choices":[{"message":{"content":"hi"}}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`

// upstream is a fake provider that counts its calls and keeps the last request.
type upstream struct {
	*httptest.Server
	calls atomic.Int32
	body  atomic.Value // map[string]any
	auth  atomic.Value // string
}

func fake(t *testing.T, h http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var m map[string]any
		_ = json.NewDecoder(r.Body).Decode(&m)
		u.body.Store(m)
		u.auth.Store(r.Header.Get("Authorization"))
		u.calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		io.WriteString(w, body)
	}
}

type gateway struct {
	*httptest.Server
	reg *metrics.Registry
	rt  *router.Router
}

// start runs a gateway with alias "x" pointing to the given upstreams in order.
func start(t *testing.T, extra string, failover bool, ups ...*upstream) *gateway {
	t.Helper()
	t.Setenv("KEY_A", "secret-a")
	var providers, targets strings.Builder
	for i, u := range ups {
		fmt.Fprintf(&providers, "  p%d: {base_url: %s/v1, api_key_env: KEY_A}\n", i, u.URL)
		fmt.Fprintf(&targets, "      - {provider: p%d, model: real%d}\n", i, i)
	}
	y := fmt.Sprintf("providers:\n%saliases:\n  x:\n    failover: %v\n    targets:\n%s%s",
		providers.String(), failover, targets.String(), extra)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return serve(t, func() *config.Config { return cfg })
}

// serve runs a gateway that takes the current configuration at each request,
// as the server does.
func serve(t *testing.T, current func() *config.Config) *gateway {
	t.Helper()
	g := &gateway{reg: metrics.New(), rt: router.New()}
	p := New(g.rt, g.reg)
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// As the server does: the deferred Finish also runs during the
		// http.ErrAbortHandler panic of an interrupted stream.
		rec := g.reg.Begin(time.Now())
		defer func() { g.reg.Finish(rec, time.Now()) }()
		p.Chat(w, r.WithContext(metrics.WithRequest(r.Context(), rec)), current())
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *gateway) post(t *testing.T, body string) (*http.Response, string) {
	t.Helper()
	res, err := http.Post(g.URL, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(b)
}

const (
	req       = `{"model":"x","messages":[],"temperature":0.5}`
	streamReq = `{"model":"x","messages":[],"stream":true}`
)

func TestRewritesRequestAndCountsTokens(t *testing.T) {
	u := fake(t, status(200, okBody))
	g := start(t, "", false, u)
	res, body := g.post(t, req)
	if res.StatusCode != 200 || body != okBody {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	sent := u.body.Load().(map[string]any)
	if sent["model"] != "real0" || sent["temperature"] != 0.5 {
		t.Errorf("sent = %v", sent)
	}
	if _, ok := sent["stream_options"]; ok {
		t.Error("stream_options must not be added by default")
	}
	if u.auth.Load() != "Bearer secret-a" {
		t.Errorf("auth = %v", u.auth.Load())
	}
	s := g.reg.Snapshot().Targets[0]
	if s.Requests != 1 || s.PromptTokens != 3 || s.CompletionTokens != 5 {
		t.Errorf("metrics = %+v", s)
	}
}

func TestFailoverAndCooldownOn429(t *testing.T) {
	first := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(429)
	})
	second := fake(t, status(200, okBody))
	g := start(t, "", true, first, second)

	for range 2 {
		if res, body := g.post(t, req); res.StatusCode != 200 {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	}
	if first.calls.Load() != 1 || second.calls.Load() != 2 {
		t.Errorf("calls = %d, %d: the cooled target must be skipped", first.calls.Load(), second.calls.Load())
	}
	left := g.rt.Remaining(router.KeyOf(config.Target{Provider: "p0", Model: "real0"}))
	if left < 110*time.Second || left > 120*time.Second {
		t.Errorf("Retry-After not honoured: %v", left)
	}
}

func TestStreamingFailoverAndUsage(t *testing.T) {
	first := fake(t, status(429, `{}`))
	release := make(chan struct{})
	second := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[],\"usage\":null}\n\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":9}}\n\ndata: [DONE]\n\n")
	})
	g := start(t, "", true, first, second)

	res, err := http.Post(g.URL, "application/json", strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	br := bufio.NewReader(res.Body)
	// The first chunk must arrive while the upstream is still blocked.
	line, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "data: ") {
		t.Fatalf("first chunk: %q %v", line, err)
	}
	close(release)
	rest, err := io.ReadAll(br)
	if err != nil || !strings.HasSuffix(string(rest), "data: [DONE]\n\n") {
		t.Fatalf("rest: %q %v", rest, err)
	}
	g.Close() // waits for the handler, which records after the stream ends
	for _, s := range g.reg.Snapshot().Targets {
		if s.Provider == "p1" && (s.PromptTokens != 7 || s.CompletionTokens != 9) {
			t.Errorf("tokens = %+v", s)
		}
	}
}

func TestIncludeUsage(t *testing.T) {
	u := fake(t, status(200, okBody))
	t.Setenv("KEY_A", "k")
	cfg, err := config.Parse([]byte("providers:\n  p: {base_url: " + u.URL + "/v1, include_usage: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := New(router.New(), metrics.New())
	call := func(body string) map[string]any {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		p.Chat(httptest.NewRecorder(), r, cfg)
		return u.body.Load().(map[string]any)
	}
	if got := call(`{"model":"p/m","stream":true}`)["stream_options"]; fmt.Sprint(got) != "map[include_usage:true]" {
		t.Errorf("stream_options = %v", got)
	}
	if got := call(`{"model":"p/m","stream":true,"stream_options":{"include_usage":false}}`)["stream_options"]; fmt.Sprint(got) != "map[include_usage:false]" {
		t.Errorf("the client's stream_options must win: %v", got)
	}
	if _, ok := call(`{"model":"p/m"}`)["stream_options"]; ok {
		t.Error("only streaming requests get stream_options")
	}
	if u.auth.Load() != "" {
		t.Error("a provider without api_key_env gets no Authorization header")
	}
}

func TestBadRequestIsReturnedAsIs(t *testing.T) {
	first := fake(t, status(400, `{"error":"bad"}`))
	second := fake(t, status(200, okBody))
	g := start(t, "", true, first, second)
	res, body := g.post(t, req)
	if res.StatusCode != 400 || body != `{"error":"bad"}` || second.calls.Load() != 0 {
		t.Errorf("%d %s", res.StatusCode, body)
	}
}

func TestAllTargetsFailed(t *testing.T) {
	cases := []struct {
		name     string
		failover bool
		codes    []int
		want     int
	}{
		{"all rate limited", true, []int{429, 429}, 429},
		{"single attempt without failover", false, []int{429, 200}, 429},
		{"mixed", true, []int{429, 500}, 502},
		{"auth is not forwarded", true, []int{401, 404}, 502},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var ups []*upstream
			for _, c := range tc.codes {
				ups = append(ups, fake(t, status(c, `{"account":"private"}`)))
			}
			g := start(t, "", tc.failover, ups...)
			res, body := g.post(t, req)
			if res.StatusCode != tc.want {
				t.Fatalf("%d %s", res.StatusCode, body)
			}
			if !strings.Contains(body, "p0/real0") || strings.Contains(body, "private") {
				t.Errorf("body = %s", body)
			}
			if tc.want == 429 && res.Header.Get("Retry-After") == "" {
				t.Error("missing Retry-After")
			}
			if !tc.failover && ups[1].calls.Load() != 0 {
				t.Error("no failover expected")
			}
		})
	}
}

func TestHeaderTimeout(t *testing.T) {
	block := make(chan struct{})
	slow := fake(t, func(w http.ResponseWriter, r *http.Request) { <-block })
	t.Cleanup(func() { close(block) })
	g := start(t, "timeouts: {header: 50ms, stream_header: 50ms}\n", false, slow)
	for _, body := range []string{req, streamReq} {
		if res, b := g.post(t, body); res.StatusCode != 504 {
			t.Errorf("%d %s", res.StatusCode, b)
		}
	}
}

// The header timeout must not cut a response that has already started.
func TestSlowStreamIsNotCut(t *testing.T) {
	u := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		time.Sleep(150 * time.Millisecond)
		io.WriteString(w, "data: [DONE]\n\n")
	})
	g := start(t, "timeouts: {stream_header: 50ms}\n", false, u)
	if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != "data: [DONE]\n\n" {
		t.Errorf("%d %q", res.StatusCode, body)
	}
}

// die sends the headers, optionally some data, then breaks the connection.
func die(data string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		io.WriteString(w, data)
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}
}

func TestFailoverBeforeFirstByte(t *testing.T) {
	second := fake(t, status(200, okBody))
	g := start(t, "", true, fake(t, die("")), second)
	if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != okBody {
		t.Errorf("%d %q", res.StatusCode, body)
	}
}

func TestNoFailoverAfterFirstByte(t *testing.T) {
	second := fake(t, status(200, okBody))
	g := start(t, "", true, fake(t, die("data: a\n\n")), second)
	res, err := http.Post(g.URL, "application/json", strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("the client must see that the stream was truncated")
	}
	if second.calls.Load() != 0 {
		t.Error("no failover once bytes were forwarded")
	}
}

func TestClientDisconnectDoesNotPenaliseTarget(t *testing.T) {
	started := make(chan struct{})
	u := fake(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	g := start(t, "", true, u)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	r, _ := http.NewRequestWithContext(ctx, "POST", g.URL, strings.NewReader(req))
	if _, err := http.DefaultClient.Do(r); err == nil {
		t.Fatal("expected cancellation")
	}
	g.Close()
	if g.rt.Remaining(router.KeyOf(config.Target{Provider: "p0", Model: "real0"})) != 0 {
		t.Error("a client leaving must not cool the target down")
	}
}

func TestMissingKeyFailsOver(t *testing.T) {
	second := fake(t, status(200, okBody))
	first := fake(t, status(200, okBody))
	t.Setenv("ABSENT_KEY", "")
	cfg, err := config.Parse([]byte(fmt.Sprintf(`
providers:
  a: {base_url: %s/v1, api_key_env: ABSENT_KEY}
  b: {base_url: %s/v1}
aliases:
  x: {failover: true, targets: [{provider: a, model: m}, {provider: b, model: m}]}
`, first.URL, second.URL)))
	if err != nil {
		t.Fatal(err)
	}
	reg := metrics.New()
	rec := httptest.NewRecorder()
	New(router.New(), reg).Chat(rec, httptest.NewRequest("POST", "/", strings.NewReader(req)), cfg)
	if rec.Code != 200 || first.calls.Load() != 0 {
		t.Errorf("%d", rec.Code)
	}
	if got := reg.Snapshot().Targets[0].Errors; got != 1 {
		t.Errorf("errors = %d", got)
	}
}

func TestInvalidRequests(t *testing.T) {
	g := start(t, "", false, fake(t, status(200, okBody)))
	for body, want := range map[string]int{
		"not json": 400, "null": 400, `{}`: 400, `{"model":1}`: 400, `{"model":"nope"}`: 404,
	} {
		if res, b := g.post(t, body); res.StatusCode != want {
			t.Errorf("%s -> %d %s", body, res.StatusCode, b)
		}
	}
}

func TestHeaderFailure(t *testing.T) {
	for _, c := range []struct {
		stopped     bool
		err, cause  error
		wantTimeout bool
	}{
		{false, nil, nil, true}, // timer fired, response arrived, cancel not run yet
		{false, nil, errHeaderTimeout, true},
		{false, errors.New("x"), errHeaderTimeout, true},
		{true, errors.New("refused"), nil, false},
	} {
		reason, timeout := headerFailure(c.stopped, c.err, c.cause)
		if timeout != c.wantTimeout || reason == "" {
			t.Errorf("%+v -> %q %v", c, reason, timeout)
		}
	}
}

func TestIsSSE(t *testing.T) {
	for in, want := range map[string]bool{
		"text/event-stream": true, "Text/Event-Stream": true, "text/event-stream; charset=utf-8": true,
		"TEXT/EVENT-STREAM;charset=utf-8": true, " text/event-stream ;x": true, "text/event-stream; =bad": true,
		"text/event-stream-extra": false, "application/json": false, "": false,
	} {
		if isSSE(http.Header{"Content-Type": {in}}) != want {
			t.Errorf("%q: want %v", in, want)
		}
	}
}

// scanAll feeds in to an sseScan in reads of size bytes and returns what the
// first read that finds data returns, or -1.
func scanAll(in string, size int) int {
	var s sseScan
	for n := min(size, len(in)); ; n = min(n+size, len(in)) {
		if i := s.next([]byte(in[:n])); i >= 0 || n == len(in) {
			return i
		}
	}
}

func TestSSEScan(t *testing.T) {
	for in, want := range map[string]int{
		"": -1, ": ping\n\n": -1, "\n\r\n": -1, "data: {}\n": 0,
		": ping\n\ndata: x\n": 8, "da": -1, "event: x\ndata: y\n": 9,
		": hb\rdata: x": 5, ": hb\r\ndata: x": 6, "\uFEFFdata: x": 3, "\uFEFF: c\ndata: x": 7,
		"\uFEFF: c\r\ndata: x": 8, "\uFEFF": -1, "\uFEFFda": -1,
		// A BOM is ignored only at the start of the stream.
		": c\n\uFEFFdata: x": -1, ": c\r\uFEFFdata: x": -1,
	} {
		for _, size := range []int{len(in) + 1, 1, 2, 3} {
			if got := scanAll(in, size); got != want {
				t.Errorf("%q in reads of %d: %d, want %d", in, size, got, want)
			}
		}
	}
}

// Each byte is examined once: a long comment that arrives one byte at a time
// must not be scanned again at every read. The bytes already passed are
// overwritten with data lines, which a second look would find.
func TestSSEScanReadsEachByteOnce(t *testing.T) {
	const poison = "\ndata:"
	b := []byte(": ")
	var s sseScan
	for i := range 4 << 10 {
		if s.next(b) >= 0 {
			t.Fatalf("after %d bytes: data found in bytes already examined", len(b))
		}
		if len(b) > len(dataField) {
			b[len(b)-1] = poison[i%len(poison)]
		}
		b = append(b, '.')
	}
}

// SSE data after a BOM or a bare CR, also split across reads.
func TestHasDataLineStarts(t *testing.T) {
	for _, parts := range [][]string{
		{"\uFEFFdata: x\n\n"},
		{"\xEF\xBB", "\xBFdata: x\n\n"},
		{": hb\rdata: x\n\n"},
		{": hb\r", "data: x\n\n"},
		{": hb\r", "\ndata: x\n\n"},
	} {
		u := fake(t, sse(func(w io.Writer, flush func(), _ *http.Request) {
			for i, p := range parts {
				if i > 0 {
					time.Sleep(10 * time.Millisecond)
				}
				io.WriteString(w, p)
				flush()
			}
		}))
		g := start(t, shortFirstData, false, u)
		want := strings.Join(parts, "")
		if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != want {
			t.Errorf("%q: %d %q", parts, res.StatusCode, body)
		}
	}
}

// sse sends the headers of a stream and then lets h write the events.
func sse(h func(w io.Writer, flush func(), r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flush := w.(http.Flusher).Flush
		flush()
		h(w, flush, r)
	}
}

// failsOver checks that a streaming request is answered by the second target
// and that the first attempt was recorded with the given reason.
func failsOver(t *testing.T, extra string, first http.HandlerFunc, reason string) *gateway {
	t.Helper()
	second := fake(t, status(200, okBody))
	g := start(t, extra, true, fake(t, first), second)
	res, body := g.post(t, streamReq)
	if res.StatusCode != 200 || body != okBody {
		t.Fatalf("%d %.200q", res.StatusCode, body)
	}
	for _, a := range g.reg.Snapshot().Recent {
		if a.Provider == "p0" {
			if a.Error != reason {
				t.Errorf("error = %q, want %q", a.Error, reason)
			}
			return g
		}
	}
	t.Error("the failed attempt was not recorded")
	return g
}

var firstTarget = config.Target{Provider: "p0", Model: "real0"}

const shortFirstData = "timeouts: {first_data: 200ms}\n"

func TestFirstDataTimeoutFailsOver(t *testing.T) {
	g := failsOver(t, shortFirstData, sse(func(_ io.Writer, _ func(), r *http.Request) {
		<-r.Context().Done()
	}), "timeout waiting for the first data")
	if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
		t.Error("a timeout must cool the target down")
	}
}

func TestFirstDataIgnoresCommentsAndBlankLines(t *testing.T) {
	failsOver(t, shortFirstData, sse(func(w io.Writer, flush func(), r *http.Request) {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case <-tick.C:
				io.WriteString(w, ": ping\n\n\r\n")
				flush()
			}
		}
	}), "timeout waiting for the first data")
}

func TestFirstDataTimeoutWithoutFailover(t *testing.T) {
	u := fake(t, sse(func(_ io.Writer, _ func(), r *http.Request) { <-r.Context().Done() }))
	g := start(t, shortFirstData, false, u)
	if res, body := g.post(t, streamReq); res.StatusCode != 504 {
		t.Errorf("%d %s", res.StatusCode, body)
	}
}

func TestHeldCommentsAreForwarded(t *testing.T) {
	first := fake(t, sse(func(w io.Writer, flush func(), _ *http.Request) {
		io.WriteString(w, ": a\n\n")
		flush()
		time.Sleep(10 * time.Millisecond)
		io.WriteString(w, "data: x\n\ndata: [DONE]\n\n")
	}))
	second := fake(t, status(200, okBody))
	g := start(t, "", true, first, second)
	res, body := g.post(t, streamReq)
	if res.StatusCode != 200 || body != ": a\n\ndata: x\n\ndata: [DONE]\n\n" || second.calls.Load() != 0 {
		t.Errorf("%d %q", res.StatusCode, body)
	}
}

func TestHeldCommentsLimit(t *testing.T) {
	g := failsOver(t, "", sse(func(w io.Writer, flush func(), r *http.Request) {
		line := ": " + strings.Repeat(".", 1021) + "\n"
		for range 70 {
			io.WriteString(w, line)
		}
		flush()
		<-r.Context().Done()
	}), "no data before limit")
	if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
		t.Error("a flood of comments must cool the target down")
	}
}

// The hold limit depends on where the first data line starts, not on how the
// bytes are split into reads: the preamble may be up to maxHeldBytes long.
func TestHeldCommentsLimitByPosition(t *testing.T) {
	comment := ": " + strings.Repeat(".", 1021) + "\n" // 1 KiB
	for lines, served := range map[int]bool{64: true, 66: false} {
		preamble := strings.Repeat(comment, lines)
		for _, parts := range [][]string{{preamble + "data: x\n\n"}, {preamble, "data: x\n\n"}, {preamble, "d", "ata: x\n\n"}} {
			first := fake(t, sse(func(w io.Writer, flush func(), _ *http.Request) {
				for i, p := range parts {
					if i > 0 {
						time.Sleep(10 * time.Millisecond)
					}
					io.WriteString(w, p)
					flush()
				}
			}))
			second := fake(t, status(200, okBody))
			g := start(t, "", true, first, second)
			res, body := g.post(t, streamReq)
			if got := second.calls.Load() == 0; res.StatusCode != 200 || got != served {
				t.Errorf("%d KiB in %d writes: %d, served by the first = %v", lines, len(parts), res.StatusCode, got)
				continue
			}
			if served && body != strings.Join(parts, "") {
				t.Errorf("%d KiB in %d writes: body of %d bytes", lines, len(parts), len(body))
			}
			if !served {
				for _, a := range g.reg.Snapshot().Recent {
					if a.Provider == "p0" && a.Error != "no data before limit" {
						t.Errorf("%d KiB in %d writes: error = %q", lines, len(parts), a.Error)
					}
				}
			}
		}
	}
}

// A line that has gone past the limit without being data rules out any data
// line within it: there is no need to wait for more bytes.
func TestHeldCommentsLimitWithoutLookahead(t *testing.T) {
	comment := ": " + strings.Repeat(".", maxHeldBytes-1) // 1 byte past the limit, unterminated
	for _, stall := range []bool{false, true} {
		g := failsOver(t, shortFirstData, sse(func(w io.Writer, flush func(), r *http.Request) {
			io.WriteString(w, comment)
			flush()
			if stall {
				<-r.Context().Done()
			}
		}), "no data before limit")
		if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
			t.Errorf("stall %v: the target must be cooled down", stall)
		}
	}
}

// Comments below the limit, in several reads, must all reach the client.
func TestManyHeldCommentsAreForwarded(t *testing.T) {
	want := strings.Repeat(": "+strings.Repeat(".", 1021)+"\n", 60) + "data: x\n\n"
	u := fake(t, sse(func(w io.Writer, _ func(), _ *http.Request) { io.WriteString(w, want) }))
	g := start(t, "", false, u)
	if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != want {
		t.Errorf("%d, %d bytes, want %d", res.StatusCode, len(body), len(want))
	}
}

func TestHasDataAcrossReads(t *testing.T) {
	u := fake(t, sse(func(w io.Writer, flush func(), _ *http.Request) {
		io.WriteString(w, "da")
		flush()
		time.Sleep(10 * time.Millisecond)
		io.WriteString(w, "ta: x\n\n")
	}))
	g := start(t, "", false, u)
	if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != "data: x\n\n" {
		t.Errorf("%d %q", res.StatusCode, body)
	}
}

func TestEmptyBodyFailsOver(t *testing.T) {
	g := failsOver(t, "", status(200, ""), "no data before end")
	if g.rt.Remaining(router.KeyOf(firstTarget)) != 0 {
		t.Error("an empty answer must not cool the target down")
	}
}

func TestOnlyCommentsThenEOFFailsOver(t *testing.T) {
	g := failsOver(t, "", sse(func(w io.Writer, _ func(), _ *http.Request) {
		io.WriteString(w, ": a\n\n")
	}), "no data before end")
	if g.rt.Remaining(router.KeyOf(firstTarget)) != 0 {
		t.Error("an empty answer must not cool the target down")
	}
}

// The rule follows the type of the response, not the "stream" of the request.
func TestFirstDataFollowsResponseType(t *testing.T) {
	second := fake(t, status(200, okBody))
	g := start(t, "", true, fake(t, status(200, okBody)), second)
	if res, body := g.post(t, streamReq); res.StatusCode != 200 || body != okBody || second.calls.Load() != 0 {
		t.Errorf("%d %q", res.StatusCode, body)
	}
}

func TestNonRetriableStatusIsForwarded(t *testing.T) {
	for _, body := range []string{`{"error":{}}`, ""} {
		first := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(400)
			io.WriteString(w, body)
		})
		second := fake(t, status(200, okBody))
		g := start(t, "", true, first, second)
		if res, got := g.post(t, streamReq); res.StatusCode != 400 || got != body || second.calls.Load() != 0 {
			t.Errorf("%d %q", res.StatusCode, got)
		}
	}
}

const shortIdle = "timeouts: {idle: 50ms}\n"

func TestIdleTimeoutCutsSilentStream(t *testing.T) {
	u := fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		io.WriteString(w, "data: a\n\n")
		flush()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	g := start(t, shortIdle, false, u)
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Post(g.URL, "application/json", strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err == nil {
		t.Error("the client must see that the stream was truncated")
	}
	g.Close()
	if got := g.reg.Snapshot().Recent[0].Error; got != "idle timeout" {
		t.Errorf("error = %q, want %q", got, "idle timeout")
	}
	if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
		t.Error("an idle stream must cool the target down")
	}
}

func TestIdleKeepsRegularStream(t *testing.T) {
	const event = "data: a\n\n"
	u := fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		for range 15 {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
			io.WriteString(w, event)
			flush()
		}
	}))
	// A wide margin over the gap, for busy machines; the whole stream still
	// lasts longer than the limit, so the timer must restart at each read.
	g := start(t, "timeouts: {idle: 200ms}\n", false, u)
	res, body := g.post(t, streamReq)
	if res.StatusCode != 200 || body != strings.Repeat(event, 15) {
		t.Errorf("%d %q", res.StatusCode, body)
	}
	g.Close()
	if got := g.reg.Snapshot().Recent[0].Error; got != "" {
		t.Errorf("error = %q", got)
	}
}

// slowWriter delays every write, like a client that drains slowly. Unlike a
// real slow client, it does not depend on the size of the socket buffers.
type slowWriter struct {
	http.ResponseWriter
	delay time.Duration
}

func (w slowWriter) Write(b []byte) (int, error) {
	time.Sleep(w.delay)
	return w.ResponseWriter.Write(b)
}

func (w slowWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// The time spent writing to a slow client is not silence of the provider.
func TestIdleIgnoresSlowClient(t *testing.T) {
	// Several times the read buffer, so that there are reads after slow writes.
	want := strings.Repeat("data: "+strings.Repeat("a", 8<<10-8)+"\n\n", 10)
	u := fake(t, sse(func(w io.Writer, _ func(), _ *http.Request) { io.WriteString(w, want) }))
	g := start(t, shortIdle, false, u)
	h := g.Config.Handler
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(slowWriter{ResponseWriter: w, delay: 100 * time.Millisecond}, r)
	}))
	defer slow.Close()

	res, err := http.Post(slow.URL, "application/json", strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || string(body) != want {
		t.Errorf("%d bytes, want %d: %v", len(body), len(want), err)
	}
	slow.Close() // waits for the handler, which records after the stream ends
	if got := g.reg.Snapshot().Recent[0].Error; got != "" {
		t.Errorf("error = %q", got)
	}
}

func TestStuckErrorBodyFailsOver(t *testing.T) {
	old := errorBodyTimeout
	errorBodyTimeout = 50 * time.Millisecond
	t.Cleanup(func() { errorBodyTimeout = old })
	first := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		io.WriteString(w, "{")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	})
	second := fake(t, status(200, okBody))
	g := start(t, "", true, first, second)
	client := &http.Client{Timeout: time.Second}
	res, err := client.Post(g.URL, "application/json", strings.NewReader(req))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 || string(body) != okBody {
		t.Errorf("%d %q %v", res.StatusCode, body, err)
	}
}

func TestClientLeavesDuringStream(t *testing.T) {
	u := fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		end := time.After(2 * time.Second)
		for {
			select {
			case <-r.Context().Done():
				return
			case <-end:
				return
			case <-tick.C:
				io.WriteString(w, "data: a\n\n")
				flush()
			}
		}
	}))
	g := start(t, "", true, u)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := res.Body.Read(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	cancel()
	g.Close() // waits for the handler to notice
	if g.rt.Remaining(router.KeyOf(firstTarget)) != 0 {
		t.Error("a client leaving must not cool the target down")
	}
}

// settledGoroutines waits for the goroutines left by earlier tests to end.
func settledGoroutines() int {
	http.DefaultClient.CloseIdleConnections()
	n := runtime.NumGoroutine()
	for range 40 {
		time.Sleep(50 * time.Millisecond)
		m := runtime.NumGoroutine()
		if m == n {
			break
		}
		n = m
	}
	return n
}

func TestTimersDoNotLeak(t *testing.T) {
	before := settledGoroutines()
	u := fake(t, sse(func(_ io.Writer, _ func(), r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
		}
	}))
	g := start(t, "timeouts: {first_data: 5ms}\n", false, u)
	for range 1000 {
		if res, body := g.post(t, streamReq); res.StatusCode != 504 {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	}
	g.Close()
	u.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		http.DefaultClient.CloseIdleConnections()
		n := runtime.NumGoroutine()
		if n >= before-2 && n <= before+2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines: %d, started with %d", n, before)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

const errorEvent = `data: {"error":{"message":"x"}}` + "\n\n"

func TestStreamError(t *testing.T) {
	for in, want := range map[string]bool{
		`data: {"error":{"message":"overloaded","code":502}}` + "\n\n":              true,
		`data: {"choices":[{"finish_reason":"error"}],"error":{"code":1}}` + "\n\n": true,
		`data: {"choices":[{"finish_reason":"error"}]}` + "\n\n":                    false,
		`data: {"error":null}` + "\n\n":                                             false,
		`data: {"error":"overloaded"}` + "\n\n":                                     false,
		`data: {"metadata":{"error":{"code":1}}}` + "\n\n":                          false,
		`data: {"choices":[{"delta":{"content":"the \"error\": {x}"}}]}` + "\n\n":   false,
		`data:{"error":{}}` + "\r\n\r\n":                                            true,
		"\uFEFF" + `data: {"error":{}}` + "\n\n":                                    true,
		`: hb` + "\r" + `data: {"error":{}}` + "\r\r":                               true,
		`data: {}` + "\r" + `data: {"error":{}}`:                                    true,
	} {
		var tb tailBuffer
		tb.add([]byte(in))
		if tb.streamError(true, true) != want {
			t.Errorf("%s", in)
		}
	}
}

func TestStreamErrorIgnoresContent(t *testing.T) {
	const body = `{"choices":[{"message":{"content":"error: none, \"error\": {}"}}]}`
	g := start(t, "", false, fake(t, status(200, body)))
	if _, got := g.post(t, req); got != body {
		t.Fatalf("body = %s", got)
	}
	g.Close() // waits for the handler, which records after the response ends
	if got := g.reg.Snapshot().Recent[0].Error; got != "" {
		t.Errorf("error = %q", got)
	}
	if g.rt.Remaining(router.KeyOf(firstTarget)) != 0 {
		t.Error("the target must not be cooled down")
	}
}

func TestStreamErrorOutsideWindow(t *testing.T) {
	var tb tailBuffer
	tb.add([]byte(errorEvent))
	event := []byte(`data: {"choices":[{"delta":{"content":"` + strings.Repeat("a", 1000) + `"}}]}` + "\n\n")
	for n := 0; n < 40<<10; n += len(event) {
		tb.add(event)
	}
	if tb.streamError(true, !tb.trimmed) {
		t.Error("an error before the kept tail cannot be seen")
	}
}

func TestStreamErrorIsRecorded(t *testing.T) {
	const body = `data: {"choices":[]}` + "\n\n" + errorEvent
	g := start(t, "", false, fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		io.WriteString(w, `data: {"choices":[]}`+"\n\n")
		flush()
		io.WriteString(w, errorEvent)
	})))
	// post fails the test if the connection is aborted.
	if res, got := g.post(t, streamReq); res.StatusCode != 200 || got != body {
		t.Fatalf("%d %q", res.StatusCode, got)
	}
	g.Close()
	if got := g.reg.Snapshot().Recent[0].Error; got != "upstream stream error" {
		t.Errorf("error = %q", got)
	}
	if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
		t.Error("the target must be cooled down")
	}
}

func TestStreamErrorAtBoundary(t *testing.T) {
	// The trim keeps the last tailSize bytes: here they start exactly at the
	// error event, or in the middle of a line that looks like one.
	for before, want := range map[string]bool{"\n": true, "\r": true, "x": false} {
		var tb tailBuffer
		tb.add([]byte(strings.Repeat("a", tailSize+100) + before +
			errorEvent + strings.Repeat("\n", tailSize-len(errorEvent))))
		if !tb.trimmed || len(tb.b) != tailSize {
			t.Fatalf("not trimmed: %d", len(tb.b))
		}
		if tb.streamError(true, false) != want {
			t.Errorf("after %q: want %v", before, want)
		}
	}
}

func TestUsageKnown(t *testing.T) {
	const full = `"usage":{"prompt_tokens":3,"completion_tokens":5}`
	// Events without "usage", enough to push what came before out of the tail.
	long := strings.Repeat(`data: {"choices":[{"delta":{"content":"`+strings.Repeat("a", 1000)+`"}}]}`+"\n\n", 40)
	for _, tc := range []struct {
		name, usage        string
		prompt, completion int64
		state              string
		split              bool // the response arrives in two chunks, cut inside usage
		followed           bool // more than the tail follows
	}{
		{name: "both", usage: full, prompt: 3, completion: 5, state: "reported"},
		{name: "zeros", usage: `"usage":{"prompt_tokens":0,"completion_tokens":0}`, state: "reported"},
		{name: "prompt only", usage: `"usage":{"prompt_tokens":4}`, prompt: 4, state: "partial"},
		{name: "empty", usage: `"usage":{}`, state: "partial"},
		{name: "null", usage: `"usage":null`, state: "missing"},
		{name: "none", usage: `"id":"x"`, state: "missing"},
		{name: "split", usage: full, prompt: 3, completion: 5, state: "reported", split: true},
		{name: "outside the tail", usage: full, state: "missing", followed: true},
	} {
		object := `{"choices":[],` + tc.usage + `}`
		for form, body := range map[string]string{
			"json": object,
			"sse":  "data: " + object + "\n\ndata: [DONE]\n\n",
		} {
			t.Run(tc.name+"/"+form, func(t *testing.T) {
				if tc.followed {
					body += long
				}
				var tb tailBuffer
				if tc.split {
					i := strings.Index(body, "prompt_tokens")
					tb.add([]byte(body[:i]))
					tb.add([]byte(body[i:]))
				} else {
					tb.add([]byte(body))
				}
				u := tb.usage()
				if u.Prompt != tc.prompt || u.Completion != tc.completion || u.state() != tc.state {
					t.Errorf("usage = %d, %d, %q; want %d, %d, %q",
						u.Prompt, u.Completion, u.state(), tc.prompt, tc.completion, tc.state)
				}
			})
		}
	}
}

// request returns the last logical request, once the gateway has finished it.
func (g *gateway) request(t *testing.T) metrics.Request {
	t.Helper()
	g.Close() // waits for the handler, which finishes the request
	requests := g.reg.Snapshot().Requests
	if len(requests) == 0 {
		t.Fatal("no request recorded")
	}
	return requests[0]
}

// withID answers like h, with the given provider request ID.
func withID(id string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Request-Id", id)
		h(w, r)
	}
}

func TestGuideCase(t *testing.T) {
	g := start(t, "", true, fake(t, withID("up-1", status(429, `{}`))), fake(t, withID("up-2", status(200, okBody))))
	res, body := g.post(t, req)
	if res.StatusCode != 200 || body != okBody {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if got := res.Header.Get("X-Upstream-Request-ID"); got != "up-2" {
		t.Errorf("X-Upstream-Request-ID = %q", got)
	}
	if got := res.Header.Get("X-Request-Id"); got != "" {
		t.Errorf("the provider's X-Request-Id must not be copied: %q", got)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeSuccess || rec.Status != 200 || rec.Alias != "x" || rec.Stream {
		t.Errorf("request = %+v", rec)
	}
	if len(rec.Attempts) != 2 {
		t.Fatalf("attempts = %+v", rec.Attempts)
	}
	for i, want := range []struct {
		class, id string
		status    int
	}{{"rate_limited", "up-1", 429}, {"", "up-2", 200}} {
		a := rec.Attempts[i]
		if a.Seq != i+1 || a.Class != want.class || a.UpstreamID != want.id || a.Status != want.status {
			t.Errorf("attempt %d = %+v", i+1, a)
		}
	}
	if a := rec.Attempts[1]; !a.PromptKnown || !a.CompletionKnown || a.UsageState != "reported" {
		t.Errorf("usage of the relayed attempt = %+v", a)
	}
	if a := rec.Attempts[0]; a.UsageState != "missing" {
		t.Errorf("usage of the failed attempt = %q", a.UsageState)
	}
	if got := g.reg.Snapshot().Service.Failovers; got != 1 {
		t.Errorf("failovers = %d", got)
	}
}

func TestUnknownModelRejected(t *testing.T) {
	g := start(t, "", true, fake(t, status(200, okBody)))
	if res, body := g.post(t, `{"model":"nope"}`); res.StatusCode != 404 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeRejected || rec.Status != 404 || rec.Reason != "model_not_found" ||
		len(rec.Attempts) != 0 || rec.Alias != "" {
		t.Errorf("request = %+v", rec)
	}
}

func TestAllTimeoutsOutcome(t *testing.T) {
	block := make(chan struct{})
	slow := func(w http.ResponseWriter, r *http.Request) { <-block }
	g := start(t, "timeouts: {header: 50ms}\n", true, fake(t, slow), fake(t, slow))
	t.Cleanup(func() { close(block) })
	if res, body := g.post(t, req); res.StatusCode != 504 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeTimeout || rec.Status != 504 || len(rec.Attempts) != 2 {
		t.Errorf("request = %+v", rec)
	}
	for _, a := range rec.Attempts {
		if a.Class != "timeout_header" {
			t.Errorf("class = %q", a.Class)
		}
	}
}

func TestCanceledDuringRelay(t *testing.T) {
	u := fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Millisecond):
				io.WriteString(w, "data: a\n\n")
				flush()
			}
		}
	}))
	g := start(t, "", true, u)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := res.Body.Read(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	cancel()
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeCanceled || len(rec.Attempts) != 1 {
		t.Fatalf("request = %+v", rec)
	}
	if a := rec.Attempts[0]; a.Class != "canceled" || a.Status != 200 || a.Error != "" {
		t.Errorf("attempt = %+v", a)
	}
	if c := g.reg.Snapshot().Service.Coverage["sse"]; c.Total != 0 {
		t.Errorf("a canceled stream must stay out of the coverage: %+v", c)
	}
}

func TestInterruptedOutcome(t *testing.T) {
	g := start(t, "", false, fake(t, die("data: a\n\n")))
	res, err := http.Post(g.URL, "application/json", strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(res.Body)
	res.Body.Close()
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeInterrupted || len(rec.Attempts) != 1 || rec.Attempts[0].Class != "stream_interrupted" {
		t.Errorf("request = %+v", rec)
	}
}

func TestStreamErrorOutcome(t *testing.T) {
	g := start(t, "", false, fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		io.WriteString(w, `data: {"choices":[]}`+"\n\n")
		flush()
		io.WriteString(w, errorEvent)
	})))
	if res, body := g.post(t, streamReq); res.StatusCode != 200 {
		t.Fatalf("%d %q", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeInterrupted || len(rec.Attempts) != 1 || rec.Attempts[0].Class != "stream_error" {
		t.Errorf("request = %+v", rec)
	}
}

func TestUsagePartialRequest(t *testing.T) {
	g := failsOver(t, shortFirstData, sse(func(_ io.Writer, _ func(), r *http.Request) {
		<-r.Context().Done()
	}), "timeout waiting for the first data")
	rec := g.request(t)
	if !rec.UsagePartial || rec.PromptTokens != 3 || rec.CompletionTokens != 5 || len(rec.Attempts) != 2 {
		t.Fatalf("request = %+v", rec)
	}
	if a := rec.Attempts[0]; a.Class != "timeout_first_data" || a.Status != 200 {
		t.Errorf("attempt = %+v", a)
	}
}

func TestUsageCompleteRequest(t *testing.T) {
	g := start(t, "", true, fake(t, status(429, `{}`)), fake(t, status(200, okBody)))
	if res, body := g.post(t, req); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.UsagePartial || rec.PromptTokens != 3 || rec.CompletionTokens != 5 {
		t.Errorf("request = %+v", rec)
	}
}

func TestNoUpstreamIDOnGatewayError(t *testing.T) {
	g := start(t, "", true, fake(t, withID("up-1", status(429, `{}`))), fake(t, withID("up-2", status(429, `{}`))))
	res, body := g.post(t, req)
	if res.StatusCode != 429 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if got := res.Header.Get("X-Upstream-Request-ID"); got != "" {
		t.Errorf("X-Upstream-Request-ID = %q", got)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeUpstreamError || rec.Status != 429 || len(rec.Attempts) != 2 {
		t.Fatalf("request = %+v", rec)
	}
	if rec.Attempts[0].UpstreamID != "up-1" || rec.Attempts[1].UpstreamID != "up-2" {
		t.Errorf("attempts = %+v", rec.Attempts)
	}
}

// A 4xx that goes back to the client is a failed attempt: it has a class.
func TestForwardedClientErrorClass(t *testing.T) {
	g := start(t, "", true, fake(t, status(400, `{"error":"bad"}`)), fake(t, status(200, okBody)))
	if res, body := g.post(t, req); res.StatusCode != 400 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeUpstreamError || len(rec.Attempts) != 1 {
		t.Fatalf("request = %+v", rec)
	}
	if a := rec.Attempts[0]; a.Class != "http_4xx" || a.Status != 400 || a.Error != "" {
		t.Errorf("attempt = %+v", a)
	}
	snap := g.reg.Snapshot()
	if got := snap.Targets[0].Errors; got != 1 {
		t.Errorf("errors = %d", got)
	}
	if c := snap.Service.Coverage["json"]; c.Total != 0 {
		t.Errorf("an error status must stay out of the coverage: %+v", c)
	}
	if g.rt.Remaining(router.KeyOf(firstTarget)) != 0 {
		t.Error("a client error must not cool the target down")
	}
}

// An error event already forwarded counts even if the client then leaves.
func TestStreamErrorThenClientLeaves(t *testing.T) {
	const body = `data: {"choices":[]}` + "\n\n" + errorEvent
	g := start(t, "", false, fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
		io.WriteString(w, body)
		flush()
		<-r.Context().Done()
	})))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, strings.NewReader(streamReq))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got := make([]byte, len(body))
	if _, err := io.ReadFull(res.Body, got); err != nil || string(got) != body {
		t.Fatalf("%q %v", got, err)
	}
	cancel()
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeInterrupted || len(rec.Attempts) != 1 {
		t.Fatalf("request = %+v", rec)
	}
	if a := rec.Attempts[0]; a.Class != "stream_error" || a.Error != "upstream stream error" {
		t.Errorf("attempt = %+v", a)
	}
	if got := g.reg.Snapshot().Targets[0].Errors; got != 1 {
		t.Errorf("errors = %d", got)
	}
	if g.rt.Remaining(router.KeyOf(firstTarget)) == 0 {
		t.Error("the target must be cooled down")
	}
}

// A client leaving while it uploads the body is no bad request.
func TestClientLeavesDuringUpload(t *testing.T) {
	u := fake(t, status(200, okBody))
	g := start(t, "", true, u)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.URL, pr)
	if err != nil {
		t.Fatal(err)
	}
	r.ContentLength = int64(len(req))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := http.DefaultClient.Do(r); err == nil {
			res.Body.Close()
		}
	}()
	pw.Write([]byte(req[:10]))
	for g.reg.Snapshot().Service.Inflight == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	pw.CloseWithError(context.Canceled) // the transport waits for the body
	<-done
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeCanceled || rec.Reason != "" || rec.Status != 400 || len(rec.Attempts) != 0 {
		t.Errorf("request = %+v", rec)
	}
	if u.calls.Load() != 0 {
		t.Error("the upstream must not be called")
	}
}

// A client that sends a short body and closes only its write side still
// reads the answer: it must be the refusal, never an implicit 200.
func TestHalfClosedUploadGetsBadBody(t *testing.T) {
	g := start(t, "", true, fake(t, status(200, okBody)))
	conn, err := net.Dial("tcp", g.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		len(req), req[:10])
	conn.(*net.TCPConn).CloseWrite()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 400 || !strings.Contains(string(body), "bad_body") {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeCanceled || rec.Reason != "" || rec.Status != 400 {
		t.Errorf("request = %+v", rec)
	}
}

// A provider that ignores "stream": true answers JSON: its usage counts as
// JSON coverage, while the attempt keeps the client's stream flag.
func TestCoverageFollowsResponseFormat(t *testing.T) {
	g := start(t, "", true, fake(t, status(200, okBody)))
	if res, body := g.post(t, streamReq); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	rec := g.request(t)
	if !rec.Attempts[0].Stream {
		t.Errorf("attempt = %+v", rec.Attempts[0])
	}
	cov := g.reg.Snapshot().Service.Coverage
	if cov["json"].Total != 1 || cov["sse"].Total != 0 {
		t.Errorf("coverage = %+v", cov)
	}
}

// flushFails buffers the writes, but the client is gone: the flush fails.
type flushFails struct{ *httptest.ResponseRecorder }

func (flushFails) FlushError() error { return io.ErrClosedPipe }

// A stream whose last flush fails did not reach the client.
func TestFailedFlushIsClientLeaving(t *testing.T) {
	reg := metrics.New()
	p := New(router.New(), reg)
	cfg, err := config.Parse([]byte("providers:\n  p0: {base_url: http://up.test/v1}\naliases:\n  x: {targets: [{provider: p0, model: m}]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	rec := reg.Begin(time.Now())
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r = r.WithContext(metrics.WithRequest(r.Context(), rec))
	const body = `data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":5}}` + "\n\ndata: [DONE]\n\n"
	upCtx, upCancel := context.WithCancelCause(context.Background())
	res := &response{
		Response: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(""))},
		first: []byte(body), eof: true, ctx: upCtx, cancel: upCancel,
	}
	target := cfg.Aliases["x"].Targets[0]
	p.relay(flushFails{httptest.NewRecorder()}, r, cfg, target, request{model: "x", stream: true}, res,
		metrics.Attempt{Time: time.Now(), Stream: true}, rec)
	if rec.Outcome != metrics.OutcomeCanceled || len(rec.Attempts) != 1 || rec.Attempts[0].Class != "canceled" {
		t.Errorf("request = %+v", rec)
	}
	reg.Finish(rec, time.Now())
	if c := reg.Snapshot().Service.Coverage["sse"]; c.Total != 0 {
		t.Errorf("a stream the client did not get must stay out of the coverage: %+v", c)
	}
}

// A client closing right after the last byte of a complete answer leaves a
// success.
func TestClientLeavesAfterLastByte(t *testing.T) {
	reg := metrics.New()
	p := New(router.New(), reg)
	cfg, err := config.Parse([]byte("providers:\n  p0: {base_url: http://up.test/v1}\naliases:\n  x: {targets: [{provider: p0, model: m}]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	rec := reg.Begin(time.Now())
	r = r.WithContext(metrics.WithRequest(ctx, rec))
	upCtx, upCancel := context.WithCancelCause(context.Background())
	res := &response{
		Response: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(okBody[5:]))},
		first: []byte(okBody[:5]), ctx: upCtx, cancel: upCancel,
	}
	w := &cancelOnLastWrite{ResponseRecorder: httptest.NewRecorder(), total: len(okBody), cancel: cancel}
	target := cfg.Aliases["x"].Targets[0]
	p.relay(w, r, cfg, target, request{model: "x"}, res, metrics.Attempt{Time: time.Now()}, rec)
	if w.Body.String() != okBody {
		t.Fatalf("body = %q", w.Body.String())
	}
	if rec.Outcome != metrics.OutcomeSuccess || len(rec.Attempts) != 1 || rec.Attempts[0].Class != "" {
		t.Errorf("request = %+v", rec)
	}
}

// cancelOnLastWrite cancels the request once the whole body is written.
type cancelOnLastWrite struct {
	*httptest.ResponseRecorder
	total  int
	cancel context.CancelFunc
}

func (w *cancelOnLastWrite) Write(b []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(b)
	if w.Body.Len() >= w.total {
		w.cancel()
	}
	return n, err
}

// A provider's request ID is kept short, whole runes only, on every path.
func TestUpstreamIDIsCapped(t *testing.T) {
	long := "a" + strings.Repeat("é", 512) // a cut at 128 bytes falls inside a rune
	g := start(t, "", true, fake(t, withID(long, status(500, "{}"))), fake(t, withID(long, status(200, okBody))))
	res, body := g.post(t, req)
	if res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if h := res.Header.Get("X-Upstream-Request-ID"); len(h) > 128 || !strings.HasPrefix(long, h) {
		t.Errorf("header of %d bytes", len(h))
	}
	rec := g.request(t)
	if len(rec.Attempts) != 2 {
		t.Fatalf("request = %+v", rec)
	}
	for _, a := range rec.Attempts {
		if id := a.UpstreamID; len(id) > 128 || len(id) < 120 || !utf8.ValidString(id) || !strings.HasPrefix(long, id) {
			t.Errorf("attempt %d: ID of %d bytes, valid UTF-8 %v", a.Seq, len(id), utf8.ValidString(id))
		}
	}
}

// A cut ID is a copy: a slice would keep the whole header alive.
func TestUpstreamIDDoesNotKeepHeader(t *testing.T) {
	long := strings.Repeat("a", 1<<20)
	id := upstreamID(http.Header{"X-Request-Id": {long}})
	if len(id) != maxUpstreamID {
		t.Fatalf("len = %d", len(id))
	}
	if unsafe.StringData(id) == unsafe.StringData(long) {
		t.Error("the capped ID shares memory with the header")
	}
}

// rawUpstream answers the given statuses in turn and keeps each raw body.
type rawUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
}

func rawFake(t *testing.T, statuses ...int) *rawUpstream {
	t.Helper()
	u := &rawUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		code := statuses[min(len(u.bodies), len(statuses)-1)]
		u.bodies = append(u.bodies, b)
		u.mu.Unlock()
		status(code, okBody)(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func chatOnce(t *testing.T, y, body string) *httptest.ResponseRecorder {
	t.Helper()
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	New(router.New(), metrics.New()).Chat(w, httptest.NewRequest("POST", "/", strings.NewReader(body)), cfg)
	return w
}

// The encoded body is reused only for the same decision on include_usage: a
// failover between a provider that asks for usage and one that does not sends
// two different bodies.
func TestBodyReuseRespectsIncludeUsage(t *testing.T) {
	first, second := fake(t, status(503, "busy")), fake(t, status(200, okBody))
	y := "providers:\n" +
		"  p0: {base_url: " + first.URL + "/v1, include_usage: true}\n" +
		"  p1: {base_url: " + second.URL + "/v1}\n" +
		"aliases:\n  x:\n    failover: true\n    targets:\n" +
		"      - {provider: p0, model: m}\n      - {provider: p1, model: m}\n"
	if w := chatOnce(t, y, streamReq); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if got := first.body.Load().(map[string]any)["stream_options"]; fmt.Sprint(got) != "map[include_usage:true]" {
		t.Errorf("p0 stream_options = %v", got)
	}
	if got, ok := second.body.Load().(map[string]any)["stream_options"]; ok {
		t.Errorf("p1 must not get stream_options: %v", got)
	}
}

// Two targets with the same provider and the same real model get the same
// bytes.
func TestBodyReuseSameModel(t *testing.T) {
	u := rawFake(t, 503, 200)
	y := "providers:\n  p: {base_url: " + u.URL + "/v1, include_usage: true}\n" +
		"aliases:\n  x:\n    failover: true\n    targets:\n" +
		"      - {provider: p, model: m}\n      - {provider: p, model: m}\n"
	if w := chatOnce(t, y, streamReq); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.bodies) != 2 || !bytes.Equal(u.bodies[0], u.bodies[1]) {
		t.Fatalf("bodies = %q", u.bodies)
	}
	var sent map[string]any
	if err := json.Unmarshal(u.bodies[1], &sent); err != nil || sent["model"] != "m" || sent["stream_options"] == nil {
		t.Errorf("sent = %v, %v", sent, err)
	}
}

// The Content-Length only sizes the read buffer: a missing, false or huge one
// still reads the real body, within the limit.
func TestParseWithoutContentLength(t *testing.T) {
	big := `{"model":"x","messages":[{"role":"user","content":"` + strings.Repeat("a", 300<<10) + `"}]}`
	parse := func(body string, length, limit int64) (request, *httptest.ResponseRecorder, bool) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.ContentLength = length
		w := httptest.NewRecorder()
		got, ok := parseRequest(w, r, limit, 30*time.Second)
		return got, w, ok
	}
	if got, w, ok := parse(big, -1, 1<<20); !ok || got.model != "x" {
		t.Errorf("without Content-Length: %v %s", ok, w.Body.String())
	}
	if _, w, ok := parse(big, -1, 100<<10); ok || w.Code != 413 {
		t.Errorf("without Content-Length, over the limit: %v %d", ok, w.Code)
	}
	// A declared length shorter than the body: parseRequest reads all the
	// reader gives, past the size it was told; net/http would cut it at 10
	// bytes, as the server case below shows.
	if got, w, ok := parse(`{"model":"abcdefgh"}`, 10, 1<<20); !ok || got.model != "abcdefgh" {
		t.Errorf("short Content-Length: %+v %s", got, w.Body.String())
	}
	// A declared length within the limit sizes the buffer only up to
	// maxPresize: a client that declares a large body and stalls holds little.
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if got, w, ok := parse(`{"model":"x"}`, 64<<20, 128<<20); !ok || got.model != "x" {
		t.Errorf("large Content-Length: %v %s", ok, w.Body.String())
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
		t.Errorf("a 64 MiB Content-Length allocated %d bytes", n)
	}
	// A declared length past the limit must not size the buffer.
	if got, w, ok := parse(`{"model":"x"}`, 1<<40, 1<<20); !ok || got.model != "x" {
		t.Errorf("huge Content-Length: %v %s", ok, w.Body.String())
	}

	// The same through a real server: the body sent chunked, then a
	// Content-Length of 10 with 20 bytes after it.
	g := start(t, "", false, fake(t, status(200, okBody)))
	r, err := http.NewRequest("POST", g.URL, io.MultiReader(strings.NewReader(big)))
	if err != nil {
		t.Fatal(err)
	}
	r.ContentLength = -1
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Errorf("chunked body: %d", res.StatusCode)
	}
	conn, err := net.Dial("tcp", g.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n"+`{"model":"abcdefgh"}`)
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	res, err = http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("false Content-Length: %d", res.StatusCode)
	}
}

// Escapes, non-ASCII text and JSON nested in strings reach the provider with
// the same value.
func TestUnicodeAndEscapesPreserved(t *testing.T) {
	u := fake(t, status(200, okBody))
	g := start(t, "", false, u)
	body := `{"model":"x","messages":[` +
		`{"role":"user","content":"perch\u00e8 \\\" \u2028 caf\u00e9 😀 \ud83d\ude00 <>&"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function",` +
		`"function":{"name":"f","arguments":"{\"a\":[1,{\"b\":\"\\u00e8\"}],\"q\":\"\\\"\"}"}}]}],` +
		`"tools":[{"type":"function","function":{"name":"f","parameters":` +
		`{"type":"object","properties":{"a":{"type":"array","items":{}}}}}}],"temperature":1e-3}`
	if res, out := g.post(t, body); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, out)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}
	want["model"] = "real0"
	if got := u.body.Load().(map[string]any); !reflect.DeepEqual(got, want) {
		t.Errorf("sent = %v\nwant %v", got, want)
	}
}

// A name that is no configured alias is bounded: it would otherwise reach the
// router and the per-target counters as it came.
func TestModelTooLong(t *testing.T) {
	g := start(t, "", true, fake(t, status(200, okBody)))
	long := strings.Repeat("a", maxModelName+1)
	res, body := g.post(t, `{"model":"`+long+`"}`)
	var e struct{ Error struct{ Type, Code string } }
	if err := json.Unmarshal([]byte(body), &e); err != nil || res.StatusCode != 400 ||
		e.Error.Type != "invalid_request_error" || e.Error.Code != "model_too_long" {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if strings.Contains(body, long) {
		t.Error("the error must not echo the name")
	}
	if targets := g.reg.Snapshot().Targets; len(targets) != 0 {
		t.Errorf("targets = %+v", targets)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeRejected || rec.Status != 400 || rec.Reason != "model_too_long" ||
		len(rec.Attempts) != 0 || rec.Alias != "" {
		t.Errorf("request = %+v", rec)
	}
}

// A passthrough name of exactly maxModelName bytes is still forwarded.
func TestModelAtLimitIsForwarded(t *testing.T) {
	u := fake(t, status(200, okBody))
	g := start(t, "", true, u)
	model := "p0/" + strings.Repeat("m", maxModelName-len("p0/"))
	if res, body := g.post(t, `{"model":"`+model+`"}`); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if got := u.body.Load().(map[string]any)["model"]; got != model[len("p0/"):] {
		t.Errorf("upstream model = %v", got)
	}
}

// The limit is for names from clients: a configured alias may be longer.
func TestLongConfiguredAliasStillWorks(t *testing.T) {
	alias := strings.Repeat("l", 300)
	g := start(t, "  "+alias+":\n    targets: [{provider: p0, model: real0}]\n", true, fake(t, status(200, okBody)))
	if res, body := g.post(t, `{"model":"`+alias+`"}`); res.StatusCode != 200 || body != okBody {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if rec := g.request(t); rec.Outcome != metrics.OutcomeSuccess || rec.Alias != alias {
		t.Errorf("request = %+v", rec)
	}
}

// stall sends the headers of a request and part of its body, then waits.
func stall(t *testing.T, addr, partial string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\n"+partial)
	return conn
}

// A body that does not arrive within body_timeout is refused with 408, and
// the gateway refused it: the client did not leave.
func TestBodyTimeout(t *testing.T) {
	for name, partial := range map[string]string{
		"content length": fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(req), req[:10]),
		"chunked":        "Transfer-Encoding: chunked\r\n\r\n5\r\n" + req[:5] + "\r\n",
		// net/http reports the expired read in the trailer as its own error.
		"chunked trailer": fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n", len(req), req),
	} {
		t.Run(name, func(t *testing.T) {
			u := fake(t, status(200, okBody))
			g := start(t, "server: {body_timeout: 100ms}\n", true, u)
			conn := stall(t, g.Listener.Addr().String(), partial)
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			started := time.Now()
			res, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(res.Body)
			if d := time.Since(started); d > time.Second {
				t.Errorf("answered after %v", d)
			}
			var e struct{ Error struct{ Type, Code string } }
			if err := json.Unmarshal(body, &e); err != nil || res.StatusCode != 408 || e.Error.Code != "body_timeout" {
				t.Fatalf("%d %s", res.StatusCode, body)
			}
			if !res.Close {
				t.Error("the connection must be closed: the rest of the body is still on the wire")
			}
			rec := g.request(t)
			if rec.Outcome != metrics.OutcomeRejected || rec.Status != 408 || rec.Reason != "body_timeout" || len(rec.Attempts) != 0 {
				t.Errorf("request = %+v", rec)
			}
			if u.calls.Load() != 0 {
				t.Error("the upstream must not be called")
			}
		})
	}
}

// The body deadline ends with the body: a long wait for the provider, or a
// long stream, is not cut by it.
func TestBodyDeadlineClearedAfterRead(t *testing.T) {
	slowStream := sse(func(w io.Writer, flush func(), r *http.Request) {
		for i := range 3 {
			time.Sleep(100 * time.Millisecond)
			fmt.Fprintf(w, "data: %d\n\n", i)
			flush()
		}
	})
	g := start(t, "server: {body_timeout: 50ms}\n", true, fake(t, slowStream))
	res, body := g.post(t, streamReq)
	if res.StatusCode != 200 || body != "data: 0\n\ndata: 1\n\ndata: 2\n\n" {
		t.Fatalf("%d %q", res.StatusCode, body)
	}
	if rec := g.request(t); rec.Outcome != metrics.OutcomeSuccess {
		t.Errorf("request = %+v", rec)
	}
}

// perProvider is a configuration with alias "x" failing over the given
// upstreams in order, each with its own "timeouts" mapping.
func perProvider(t *testing.T, extra string, ups []*upstream, timeouts ...string) *config.Config {
	t.Helper()
	var providers, targets strings.Builder
	for i, u := range ups {
		fmt.Fprintf(&providers, "  p%d: {base_url: %s/v1, timeouts: %s}\n", i, u.URL, timeouts[i])
		fmt.Fprintf(&targets, "      - {provider: p%d, model: real%d}\n", i, i)
	}
	y := fmt.Sprintf("providers:\n%saliases:\n  x:\n    failover: true\n    targets:\n%s%s",
		providers.String(), targets.String(), extra)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// mute never answers.
func mute(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

func near(t *testing.T, what string, got, want time.Duration) {
	t.Helper()
	if d := got - want; d < -40*time.Millisecond || d > 40*time.Millisecond {
		t.Errorf("%s took %v, want about %v", what, got, want)
	}
}

func TestPerProviderHeaderTimeout(t *testing.T) {
	ups := []*upstream{fake(t, mute), fake(t, mute)}
	cfg := perProvider(t, "timeouts: {header: 120s}\n", ups, "{header: 50ms}", "{header: 150ms}")
	g := serve(t, func() *config.Config { return cfg })
	start := time.Now()
	res, body := g.post(t, req)
	if d := time.Since(start); res.StatusCode != 504 || d < 180*time.Millisecond || d > 600*time.Millisecond {
		t.Fatalf("%d after %v: %s", res.StatusCode, d, body)
	}
	rec := g.request(t)
	if len(rec.Attempts) != 2 {
		t.Fatalf("attempts = %+v", rec.Attempts)
	}
	near(t, "first attempt", rec.Attempts[0].Latency, 50*time.Millisecond)
	near(t, "second attempt", rec.Attempts[1].Latency, 150*time.Millisecond)
}

// A request keeps the timeouts of the configuration it started with.
func TestPerProviderTimeoutReload(t *testing.T) {
	arrived := make(chan struct{}, 2)
	u := []*upstream{fake(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		mute(w, r)
	})}
	const noCooldown = "cooldown: {error: 0s}\n"
	first := perProvider(t, noCooldown, u, "{header: 50ms}")
	second := perProvider(t, noCooldown, u, "{header: 300ms}")
	var current atomic.Pointer[config.Config]
	current.Store(first)
	g := serve(t, current.Load)
	go func() {
		<-arrived
		current.Store(second)
	}()
	for _, want := range []time.Duration{50 * time.Millisecond, 300 * time.Millisecond} {
		start := time.Now()
		if res, body := g.post(t, req); res.StatusCode != 504 {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
		near(t, "request", time.Since(start), want)
		current.Store(second)
	}
}

// The other three timeouts follow the provider too.
func TestPerProviderPhaseTimeouts(t *testing.T) {
	headersThenSilence := sse(func(_ io.Writer, _ func(), r *http.Request) { <-r.Context().Done() })
	for name, tc := range map[string]struct {
		upstream http.HandlerFunc
		timeouts string
		reason   string
	}{
		"stream_header": {mute, "{stream_header: 50ms}", "timeout waiting for response headers"},
		"first_data":    {headersThenSilence, "{first_data: 50ms}", "timeout waiting for the first data"},
	} {
		t.Run(name, func(t *testing.T) {
			ups := []*upstream{fake(t, tc.upstream)}
			cfg := perProvider(t, "", ups, tc.timeouts)
			g := serve(t, func() *config.Config { return cfg })
			client := &http.Client{Timeout: 3 * time.Second}
			res, err := client.Post(g.URL, "application/json", strings.NewReader(streamReq))
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 504 {
				t.Fatalf("status = %d", res.StatusCode)
			}
			if got := g.request(t).Attempts[0].Error; got != tc.reason {
				t.Errorf("error = %q, want %q", got, tc.reason)
			}
		})
	}
	t.Run("idle", func(t *testing.T) {
		ups := []*upstream{fake(t, sse(func(w io.Writer, flush func(), r *http.Request) {
			io.WriteString(w, "data: a\n\n")
			flush()
			<-r.Context().Done()
		}))}
		cfg := perProvider(t, "", ups, "{idle: 50ms}")
		g := serve(t, func() *config.Config { return cfg })
		client := &http.Client{Timeout: 3 * time.Second}
		res, err := client.Post(g.URL, "application/json", strings.NewReader(streamReq))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if _, err := io.ReadAll(res.Body); err == nil {
			t.Error("the client must see that the stream was truncated")
		}
		if got := g.request(t).Attempts[0].Error; got != "idle timeout" {
			t.Errorf("error = %q, want %q", got, "idle timeout")
		}
	})
}

// liveHeap returns the live heap after a full collection.
func liveHeap() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// The encoded body is not kept while the answer streams: the transport holds
// the outgoing request until the response ends, so the body must not be
// reachable from it.
func TestEncodedBodyFreedDuringRelay(t *testing.T) {
	const size = 16 << 20
	release := make(chan struct{})
	defer close(release) // also on a failure, or the server's Close would wait
	u := &upstream{Server: httptest.NewServer(sse(func(w io.Writer, flush func(), r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "data: {\"choices\":[]}\n\n")
		flush()
		<-release
		io.WriteString(w, "data: [DONE]\n\n")
	}))}
	t.Cleanup(u.Close)
	g := start(t, "server: {max_body_bytes: 33554432}\n", false, u)
	body := `{"model":"x","stream":true,"messages":[{"role":"user","content":"` + strings.Repeat("a", size) + `"}]}`

	before := liveHeap()
	res, err := http.Post(g.URL, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	line, err := bufio.NewReader(res.Body).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "data:") {
		t.Fatalf("first line %q, %v", line, err)
	}
	// The gateway is now in relay, waiting for the next chunk.
	during := liveHeap()
	runtime.KeepAlive(body) // in both samples, so it cannot offset a retained copy
	grown := int64(during) - int64(before)
	t.Logf("live heap grew by %.1f MiB", float64(grown)/(1<<20))
	if grown > size/4 {
		t.Errorf("live heap grew by %.1f MiB during the relay of a %d MiB prompt",
			float64(grown)/(1<<20), size>>20)
	}
}

// An upstream that answers before reading the body still gets all of it,
// byte for byte, although the gateway releases the body as soon as the
// first data arrives.
func TestEarlyReplyStillGetsWholeBody(t *testing.T) {
	got := make(chan []byte, 1)
	u := &upstream{Server: httptest.NewServer(sse(func(w io.Writer, flush func(), r *http.Request) {
		io.WriteString(w, "data: {\"choices\":[]}\n\n")
		flush()
		time.Sleep(20 * time.Millisecond) // the gateway is relaying by now
		b, err := io.ReadAll(r.Body)
		if err != nil || int64(len(b)) != r.ContentLength {
			t.Errorf("read %d of %d bytes: %v", len(b), r.ContentLength, err)
		}
		got <- b
		io.WriteString(w, "data: [DONE]\n\n")
	}))}
	t.Cleanup(u.Close)
	g := start(t, "", false, u)
	prompt := strings.Repeat("è😀\\\"", 1<<20) // ~8 MiB once encoded
	body := `{"model":"x","stream":true,"messages":[{"role":"user","content":"` + prompt + `"}]}`
	res, out := g.post(t, body)
	if res.StatusCode != 200 || !strings.HasSuffix(out, "data: [DONE]\n\n") {
		t.Fatalf("%d %.200s", res.StatusCode, out)
	}
	var sent, want map[string]any
	if err := json.Unmarshal(<-got, &sent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}
	want["model"] = "real0"
	if !reflect.DeepEqual(sent, want) {
		t.Error("the body sent differs from the one received")
	}
}

// A redirect is never followed: the headers and the key must not reach
// another destination. It is a failed attempt, before any byte to the client.
func TestRedirectNotFollowed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		location func(other string) string
	}{
		{"302", http.StatusFound, req, func(o string) string { return o + "/steal?secret-loc" }},
		{"307 streaming", http.StatusTemporaryRedirect, streamReq, func(o string) string { return o + "/steal?secret-loc" }},
		// The client parses Location before asking whether to follow it, and
		// its error would quote the value.
		{"unparseable Location", http.StatusFound, req, func(string) string { return "http://%zz/secret-loc" }},
		{"no Location", http.StatusFound, req, func(string) string { return "" }},
		{"304", http.StatusNotModified, req, func(string) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stolen atomic.Int32
			other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stolen.Add(1) }))
			t.Cleanup(other.Close)
			first := fake(t, func(w http.ResponseWriter, r *http.Request) {
				if loc := tc.location(other.URL); loc != "" {
					w.Header().Set("Location", loc)
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, "secret-body")
			})
			second := fake(t, status(200, okBody))
			g := start(t, "", true, first, second)
			res, out := g.post(t, tc.body)
			if res.StatusCode != 200 || out != okBody {
				t.Fatalf("%d %s", res.StatusCode, out)
			}
			a := g.request(t).Attempts[0]
			if a.Class != "redirect" || a.Status != tc.code || a.Error != strconv.Itoa(tc.code) {
				t.Errorf("attempt = %+v", a)
			}
			if stolen.Load() != 0 {
				t.Errorf("the redirect was followed %d times", stolen.Load())
			}
			if g.rt.Remaining(router.Key{Provider: "p0", Model: "real0"}) <= 0 {
				t.Error("no cooldown after a redirect")
			}
		})
	}
}

// With no other target the client gets a gateway error that says nothing about
// where the provider pointed.
func TestRedirectWithoutFailover(t *testing.T) {
	u := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://%zz/secret-loc")
		w.WriteHeader(http.StatusFound)
		io.WriteString(w, "secret-body")
	})
	g := start(t, "", false, u)
	res, out := g.post(t, req)
	if res.StatusCode != http.StatusBadGateway || strings.Contains(out, "secret") || res.Header.Get("Location") != "" {
		t.Errorf("%d %s %q", res.StatusCode, out, res.Header.Get("Location"))
	}
}

// A provider's headers go to that provider only, on every attempt, and do not
// replace the ones the gateway sets.
func TestProviderHeaders(t *testing.T) {
	var got [2]atomic.Value
	handler := func(i, code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got[i].Store(r.Header.Clone())
			status(code, okBody)(w, r)
		}
	}
	p0, p1 := fake(t, handler(0, 500)), fake(t, handler(1, 200))
	t.Setenv("KEY_A", "secret-a")
	cfg, err := config.Parse(fmt.Appendf(nil, `
providers:
  p0: {base_url: %s/v1, api_key_env: KEY_A, headers: {x-title: gollm, HTTP-Referer: "http://example.test"}}
  p1: {base_url: %s/v1, api_key_env: KEY_A}
aliases:
  x: {failover: true, targets: [{provider: p0, model: a}, {provider: p1, model: b}]}
`, p0.URL, p1.URL))
	if err != nil {
		t.Fatal(err)
	}
	g := serve(t, func() *config.Config { return cfg })
	if res, out := g.post(t, req); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, out)
	}
	h0, h1 := got[0].Load().(http.Header), got[1].Load().(http.Header)
	if h0.Get("X-Title") != "gollm" || h0.Get("HTTP-Referer") != "http://example.test" {
		t.Errorf("p0 got %v", h0)
	}
	if h0.Get("Authorization") != "Bearer secret-a" || h0.Get("Content-Type") != "application/json" {
		t.Errorf("p0 got %v", h0)
	}
	if h1.Get("X-Title") != "" || h1.Get("HTTP-Referer") != "" {
		t.Errorf("p1 got the headers of p0: %v", h1)
	}
}

func TestHeldBody(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 100_000)
	h := newHeldBody(data)
	r, err := h.open()
	if err != nil {
		t.Fatal(err)
	}
	// Released while a reader is in the middle: that reader still sends it
	// all, read from another goroutine as the transport does.
	first := make([]byte, 10)
	if _, err := io.ReadFull(r, first); err != nil {
		t.Fatal(err)
	}
	done := make(chan []byte)
	go func() {
		rest, _ := io.ReadAll(r)
		done <- rest
	}()
	h.release()
	if got := append(first, <-done...); !bytes.Equal(got, data) {
		t.Errorf("read %d bytes, want %d identical", len(got), len(data))
	}
	if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Errorf("read after the end = %d, %v", n, err)
	}
	r.Close()
	if _, err := h.open(); !errors.Is(err, errBodyReleased) {
		t.Errorf("open after release: %v", err)
	}
	if h.size != int64(len(data)) {
		t.Errorf("size = %d", h.size)
	}
	var nilBody *heldBody
	nilBody.release() // no panic
}

func TestAllCoolingResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second router.Cause
		status int
	}{
		{"all rate limited", router.CauseRateLimit, http.StatusTooManyRequests},
		{"mixed causes", router.CauseError, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := fake(t, status(200, okBody)), fake(t, status(200, okBody))
			g := start(t, "    when_all_cooling: refuse\n", true, a, b)
			g.rt.Cooldown(router.Key{Provider: "p0", Model: "real0"}, time.Now().Add(time.Hour), router.CauseRateLimit)
			g.rt.Cooldown(router.Key{Provider: "p1", Model: "real1"}, time.Now().Add(9500*time.Millisecond), tc.second)
			res, body := g.post(t, req)
			if res.StatusCode != tc.status || !strings.Contains(body, `"code":"all_targets_cooling"`) {
				t.Fatalf("%d %s", res.StatusCode, body)
			}
			if got := res.Header.Get("Retry-After"); got != "10" {
				t.Errorf("Retry-After = %q, want 10", got)
			}
			if n := a.calls.Load() + b.calls.Load(); n != 0 {
				t.Errorf("upstream calls = %d", n)
			}
			rec := g.request(t)
			if rec.Outcome != metrics.OutcomeRejected || rec.Status != tc.status ||
				rec.Reason != "all_targets_cooling" || rec.Alias != "x" || len(rec.Attempts) != 0 {
				t.Errorf("request = %+v", rec)
			}
		})
	}
}

func TestPassthroughDisabled(t *testing.T) {
	up := fake(t, status(200, okBody))
	g := start(t, "server: {passthrough: false}\n", true, up)
	res, body := g.post(t, `{"model":"p0/real","messages":[]}`)
	if res.StatusCode != 404 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	// The same answer as a model that does not exist.
	_, missing := g.post(t, `{"model":"nope/real","messages":[]}`)
	if want := strings.Replace(missing, "nope/real", "p0/real", 1); body != want {
		t.Errorf("body = %s, want %s", body, want)
	}
	if strings.Contains(body, "provider/model") {
		t.Errorf("body suggests direct names, which are disabled: %s", body)
	}
	if !strings.Contains(body, `"code":"model_not_found"`) {
		t.Errorf("body = %s", body)
	}
	if n := up.calls.Load(); n != 0 {
		t.Errorf("upstream calls = %d", n)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeRejected || rec.Status != 404 || rec.Reason != "model_not_found" ||
		len(rec.Attempts) != 0 || rec.Alias != "" {
		t.Errorf("request = %+v", rec)
	}
}

func TestCapabilities(t *testing.T) {
	cases := []struct {
		body   string
		images bool
		tools  bool
	}{
		{`{"tools":[{"type":"function"}]}`, false, true},
		{`{"tools":[]}`, false, false},
		{`{"messages":[{"content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`, true, false},
		{`{"messages":[{"content":"image_url"}]}`, false, false},
		{`{"messages":[{"content":[{"type":"text","text":"\"image_url\""}]}]}`, false, false},
		{`{"tools":null,"messages":null}`, false, false},
		{`{"tools": [ ] ,"messages": [ {"content" : [ {"type" : "image_url"} ]} ]}`, true, false},
		{`{"tools":[ {"type":"function"} ],"messages":"bad"}`, false, true},
		// Keys match exactly, unlike encoding/json struct fields.
		{`{"messages":[{"content":[{"type":"text","text":"hi","Type":"image_url"}]}]}`, false, false},
		{`{"messages":[{"content":[{"Type":"text","type":"image_url"}]}]}`, true, false},
		{`{"messages":[{"Content":[{"type":"image_url"}]}]}`, false, false},
		{`{"messages":[{"content":[{"type":"image\u005furl"}]}]}`, true, false},
		{`{"messages":[{"cont\u0065nt":[{"typ\u0065":"image_url"}]}]}`, true, false},
		// The last of duplicate keys counts, as in encoding/json.
		{`{"messages":[{"content":[{"type":"image_url","type":"text"}]}]}`, false, false},
		{`{"messages":[{"content":[{"type":"image_url"}],"content":"x"}]}`, false, false},
		{`{"messages":[{"content":[{"type":["image_url"]},{"type":{"a":"image_url"}}]}]}`, false, false},
		{`{"messages":[{"content":[{"text":"]}{[\"","type":"image_url"}]}]}`, true, false},
		{`{"messages":[{"x":[1,{"a":"}"}],"content":[{"n":-1.5e3,"b":true,"z":null,"type":"image_url"}]}]}`, true, false},
		{`{"messages":[1,"s",null,[],{"content":[1,null,"image_url",{"type":"image_url"}]}]}`, true, false},
		{`{"messages":{"content":[{"type":"image_url"}]}}`, false, false},
		{`{"messages":[{"role":"user"},{"content":[{"type":"text"},{"type":"image_url"}]}],"tools":[{}]}`, true, true},
	}
	for _, tc := range cases {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.body), &fields); err != nil {
			t.Fatal(err)
		}
		got := detectNeeds(fields)
		if want := (router.Needs{Images: tc.images, Tools: tc.tools}); got != want {
			t.Errorf("%s: %+v, want %+v", tc.body, got, want)
		}
	}
}

// declared runs a gateway with alias "x" on the given upstreams, each target
// lacking the capabilities of the same index.
func declared(t *testing.T, unsupported []string, ups ...*upstream) *gateway {
	t.Helper()
	var providers, targets strings.Builder
	for i, u := range ups {
		fmt.Fprintf(&providers, "  p%d: {base_url: %s/v1}\n", i, u.URL)
		fmt.Fprintf(&targets, "      - {provider: p%d, model: real%d, unsupported: %s}\n", i, i, unsupported[i])
	}
	y := fmt.Sprintf("providers:\n%saliases:\n  x:\n    failover: true\n    targets:\n%s", providers.String(), targets.String())
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return serve(t, func() *config.Config { return cfg })
}

const toolsReq = `{"model":"x","messages":[],"tools":[{"type":"function"}]}`

func TestNoCompatibleTarget(t *testing.T) {
	a, b := fake(t, status(200, okBody)), fake(t, status(200, okBody))
	g := declared(t, []string{"[tools]", "[images, tools]"}, a, b)
	res, body := g.post(t, toolsReq)
	if res.StatusCode != 400 || !strings.Contains(body, `"code":"no_compatible_target"`) ||
		!strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if n := a.calls.Load() + b.calls.Load(); n != 0 {
		t.Errorf("upstream calls = %d", n)
	}
	rec := g.request(t)
	if rec.Outcome != metrics.OutcomeRejected || rec.Status != 400 || rec.Reason != "no_compatible_target" ||
		len(rec.Attempts) != 0 || rec.Alias != "x" {
		t.Errorf("request = %+v", rec)
	}
}

func TestIncompatibleTargetNotCalled(t *testing.T) {
	a, b := fake(t, status(200, okBody)), fake(t, status(200, okBody))
	g := declared(t, []string{"[tools]", "[]"}, a, b)
	if res, body := g.post(t, toolsReq); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	// A request without tools still goes to the first target.
	if res, body := g.post(t, req); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Errorf("calls = %d, %d, want 1, 1", a.calls.Load(), b.calls.Load())
	}
}

func TestDetectNeedsDoesNotAllocate(t *testing.T) {
	// Many messages and parts, and a long text: nothing is copied or kept.
	many := strings.Repeat(`{},`, 10000)
	body := `{"messages":[` + many + `{"role":"user","content":[` + many +
		`{"type":"text","text":"` + strings.Repeat(`a\"`, 10000) + `"}]}],"tools":[{"type":"function"}]}`
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	if got := detectNeeds(fields); got != (router.Needs{Tools: true}) {
		t.Fatalf("needs = %+v", got)
	}
	if n := testing.AllocsPerRun(10, func() { detectNeeds(fields) }); n != 0 {
		t.Errorf("allocations = %v, want 0", n)
	}
}
