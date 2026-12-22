// Package proxy forwards chat completions to the upstream providers,
// with failover between targets.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/alessiogilardi/gollm/internal/config"
	"github.com/alessiogilardi/gollm/internal/metrics"
	"github.com/alessiogilardi/gollm/internal/router"
)

const (
	bufferSize = 8 << 10
	// maxHeldBytes bounds what is held back while a stream has sent only
	// comments and blank lines: the first data line must start within it.
	maxHeldBytes = 64 << 10
)

var (
	errHeaderTimeout    = errors.New("timeout waiting for response headers")
	errFirstDataTimeout = errors.New("timeout waiting for the first data")
	errIdleTimeout      = errors.New("idle timeout")
)

// errorBodyTimeout bounds the draining of an error body. Tests shorten it.
var errorBodyTimeout = 2 * time.Second

// Proxy forwards requests. It is safe for concurrent use.
type Proxy struct {
	router  *router.Router
	metrics *metrics.Registry
	client  *http.Client
}

// New returns a Proxy with its own connection pool.
func New(rt *router.Router, reg *metrics.Registry) *Proxy {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 16 // the default, 2, would reconnect under load
	// Transparent gzip would buffer the stream while decompressing.
	transport.DisableCompression = true
	// No Client.Timeout: it would also limit the body and cut long streams.
	return &Proxy{router: rt, metrics: reg, client: &http.Client{Transport: transport}}
}

// request is a client request after parsing.
type request struct {
	fields map[string]json.RawMessage // the whole body, forwarded as it is
	model  string
	stream bool
}

// Chat handles POST /v1/chat/completions using one configuration snapshot.
// It fills the logical request carried by the context, if any, with the
// attempts and the outcome.
func (p *Proxy) Chat(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	rec := metrics.RequestFrom(r.Context())
	if rec == nil {
		rec = &metrics.Request{} // not recorded anywhere
	}
	req, ok := parseRequest(w, r, cfg.Server.MaxBodyBytes, cfg.Server.BodyTimeout)
	if !ok {
		return
	}
	rec.Stream = req.stream
	if _, alias := cfg.Aliases[req.model]; !alias && len(req.model) > maxModelName {
		reject(w, rec, rejection{http.StatusBadRequest, "model_too_long", "model name too long"})
		return
	}
	var needs router.Needs
	if a, ok := cfg.Aliases[req.model]; ok && a.DeclaresUnsupported() {
		needs = detectNeeds(req.fields)
	}
	plan, err := p.router.Plan(cfg, req.model, needs)
	if errors.Is(err, router.ErrNoCompatibleTarget) {
		rec.Alias = plan.Alias
		reject(w, rec, rejection{http.StatusBadRequest, "no_compatible_target", "no target of this model supports the request"})
		return
	}
	var cooling *router.CoolingError
	if errors.As(err, &cooling) {
		if rec != nil {
			rec.Alias = plan.Alias
		}
		refuseCooling(w, rec, cooling)
		return
	}
	if err != nil {
		reject(w, rec, rejection{http.StatusNotFound, "model_not_found", err.Error()})
		return
	}
	rec.Alias = plan.Alias
	if rec.Alias == "" {
		rec.Alias = "_passthrough"
	}

	var failures []failure
	var cache bodyCache
	for i, target := range plan.Targets {
		if i == 1 {
			p.metrics.FailoverStarted(rec.Alias)
		}
		attempt := metrics.Attempt{
			Time: time.Now(), Alias: plan.Alias, Stream: req.stream,
			Provider: target.Provider, Model: target.Model,
		}
		res, fail := p.send(r.Context(), cfg, target, req, &cache)
		if r.Context().Err() != nil {
			// The client left: that says nothing about the provider, so the
			// attempt enters only the logical request.
			if res != nil {
				attempt.Status, attempt.UpstreamID = res.StatusCode, upstreamID(res.Header)
				res.close()
			} else if fail != nil {
				attempt.Status, attempt.UpstreamID = fail.status, fail.upstreamID
			}
			attempt.Class, attempt.UsageState = "canceled", "missing"
			attempt.Latency = time.Since(attempt.Time)
			appendAttempt(rec, attempt)
			rec.Outcome = metrics.OutcomeCanceled
			return
		}
		if fail != nil {
			p.cooldown(cfg, target, fail)
			attempt.Status, attempt.Error = fail.status, fail.reason
			attempt.UpstreamID, attempt.Class, attempt.UsageState = fail.upstreamID, fail.class, "missing"
			attempt.Latency = time.Since(attempt.Time)
			p.addAttempt(rec, attempt)
			slog.Warn("upstream attempt failed", "provider", target.Provider, "model", target.Model, "reason", fail.reason)
			failures = append(failures, *fail)
			continue
		}
		// Nothing past this point reads the body. The transport keeps the
		// outgoing request until the response ends, so only releasing the
		// encoded body frees it while a long answer streams: see heldBody.
		cache.held.release()
		req.fields, cache = nil, bodyCache{}
		p.relay(w, r, cfg, target, req, res, attempt, rec)
		return
	}
	p.allFailed(w, rec, failures)
}

// addAttempt records an attempt in the target counters and in rec.
func (p *Proxy) addAttempt(rec *metrics.Request, a metrics.Attempt) {
	a.Seq, a.LatencyMS = len(rec.Attempts)+1, a.Latency.Milliseconds()
	p.metrics.Record(a)
	appendAttempt(rec, a)
}

// appendAttempt adds an attempt to rec only, with its usage. Only the known
// counts are summed; the usage is partial if an attempt that may have
// generated tokens did not report them.
func appendAttempt(rec *metrics.Request, a metrics.Attempt) {
	a.Seq = len(rec.Attempts) + 1
	a.LatencyMS = a.Latency.Milliseconds()
	rec.Attempts = append(rec.Attempts, a)
	if a.PromptKnown {
		rec.PromptTokens += a.PromptTokens
	}
	if a.CompletionKnown {
		rec.CompletionTokens += a.CompletionTokens
	}
	generated := a.Status/100 == 2 || a.Class == "timeout_first_data" || a.Class == "timeout_idle"
	if generated && a.UsageState != "reported" {
		rec.UsagePartial = true
	}
}

// detectNeeds finds what a request uses among the capabilities a target can
// declare unsupported: tools with a non-empty tools array, images with a
// message content part of type image_url. Only the types of the content parts
// are decoded, so a text that mentions image_url does not count. A field that
// does not decode needs nothing: the provider judges the request.
func detectNeeds(fields map[string]json.RawMessage) router.Needs {
	var needs router.Needs
	// fields holds valid JSON values: an array is non-empty unless its first
	// byte after '[' and any space is ']'.
	if t := fields["tools"]; len(t) > 0 && t[0] == '[' {
		rest := bytes.TrimLeft(t[1:], " \t\r\n")
		needs.Tools = len(rest) > 0 && rest[0] != ']'
	}
	// Maps, not structs: encoding/json matches struct fields regardless of
	// case, and an extra "Type" key must not stand for "type".
	var messages []map[string]imageParts
	if json.Unmarshal(fields["messages"], &messages) == nil {
		for _, m := range messages {
			needs.Images = needs.Images || bool(m["content"])
		}
	}
	return needs
}

// imageParts is true for a message content that is an array with a part of
// type image_url. Every value of a message decodes through it, from the body
// in place: a text content is skipped, not copied.
type imageParts bool

func (p *imageParts) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '[' {
		return nil
	}
	var parts []map[string]partType
	if json.Unmarshal(b, &parts) != nil {
		return nil
	}
	for _, part := range parts {
		if part["type"] {
			*p = true
		}
	}
	return nil
}

// partType is true for the string "image_url". Every value of a content part
// decodes through it: only short strings are decoded.
type partType bool

func (p *partType) UnmarshalJSON(b []byte) error {
	var s string
	if len(b) > 0 && b[0] == '"' && len(b) <= 64 && json.Unmarshal(b, &s) == nil {
		*p = s == "image_url"
	}
	return nil
}

// rejection is a request refused by the gateway before any attempt.
type rejection struct {
	status        int
	code, message string
}

// reject answers with a local refusal and notes it in rec, which may be nil.
func reject(w http.ResponseWriter, rec *metrics.Request, bad rejection) {
	if rec != nil {
		rec.Outcome, rec.Status, rec.Reason = metrics.OutcomeRejected, bad.status, bad.code
	}
	WriteError(w, bad.status, "invalid_request_error", bad.code, bad.message)
}

// refuseCooling refuses a request no target can take now: 429 if only quotas
// stand in the way, otherwise 503, with the time of the first expiry.
func refuseCooling(w http.ResponseWriter, rec *metrics.Request, e *router.CoolingError) {
	status := http.StatusServiceUnavailable
	if e.RateLimited {
		status = http.StatusTooManyRequests
	}
	setRetryAfter(w, e.RetryAfter)
	const code = "all_targets_cooling"
	if rec != nil {
		rec.Outcome, rec.Status, rec.Reason = metrics.OutcomeRejected, status, code
	}
	WriteError(w, status, "upstream_error", code, "all targets are cooling down, retry later")
}

// setRetryAfter sets the header in whole seconds, rounded up and at least 1.
func setRetryAfter(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(int(math.Ceil(wait.Seconds())), 1)))
}

// errBodyTimeout refuses a body that did not arrive within body_timeout.
var errBodyTimeout = rejection{http.StatusRequestTimeout, "body_timeout", "request body not received in time"}

// maxModelName bounds a model name that is no configured alias, before it
// reaches the router and the per-target counters.
const maxModelName = 256

// parseRequest reads the body within timeout. On a bad one it answers, notes
// the refusal in the request carried by the context and returns false. A body
// that does not arrive in time is refused with 408. A client that left during
// the upload is no bad request: it is noted as canceled. It still gets the
// refusal, since one that only closed its write side can read it, and an
// empty handler would answer 200.
func parseRequest(w http.ResponseWriter, r *http.Request, limit int64, timeout time.Duration) (request, bool) {
	// Where the writer has no deadlines, as httptest.ResponseRecorder, the
	// body is read without one.
	rc := http.NewResponseController(w)
	until := time.Now().Add(timeout)
	deadline := rc.SetReadDeadline(until) == nil
	req, bad := decodeRequest(w, r, limit)
	if bad != nil && bad.code == "bad_body" && deadline && !time.Now().Before(until) {
		// A read that failed once the deadline passed failed because of
		// it, also where net/http reports its own error instead, as for a
		// chunked body cut in its trailer.
		bad = &errBodyTimeout
	}
	if bad == nil {
		if deadline {
			// A deadline left behind would hit the read with which
			// net/http watches for the client leaving, and cancel the
			// request in the middle of the answer. net/http clears it
			// too when that read starts at the end of the body; this
			// does not rely on it.
			_ = rc.SetReadDeadline(time.Time{})
		}
		return req, true
	}
	// After a refusal the deadline stays: it also bounds the reading of what
	// is left of the body once the handler returns.
	rec := metrics.RequestFrom(r.Context())
	if bad.code == "body_timeout" {
		// Checked first: the expired read also cancels the request context.
		// The rest of the body is still on the wire, so the connection
		// cannot carry another request.
		w.Header().Set("Connection", "close")
		reject(w, rec, *bad)
		return req, false
	}
	if bad.code == "bad_body" && r.Context().Err() != nil {
		WriteError(w, bad.status, "invalid_request_error", bad.code, bad.message)
		if rec != nil {
			// The status written, as for a canceled relay; no reason, since
			// the gateway refused nothing.
			rec.Outcome, rec.Status = metrics.OutcomeCanceled, bad.status
		}
		return req, false
	}
	reject(w, rec, *bad)
	return req, false
}

// baseWriter unwraps w down to the server's own writer. MaxBytesReader looks
// for that writer's unexported method, without unwrapping, to close the
// connection after an oversized body instead of draining it.
func baseWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		w = u.Unwrap()
	}
}

// maxPresize bounds the buffer allocated from the declared Content-Length
// before any byte of the body has arrived. It covers a 200 KiB prompt; a
// larger body grows from here as its bytes arrive.
const maxPresize = 256 << 10

func decodeRequest(w http.ResponseWriter, r *http.Request, limit int64) (request, *rejection) {
	var req request
	// A declared length within the limit sizes the buffer at once, so the
	// body is not copied while it grows; the extra MinRead bytes leave room
	// for the read that finds the end. The length is only a claim: up to
	// maxPresize is allocated before the bytes arrive, so a client that
	// declares a large body and stalls holds little; past it the buffer
	// grows with the data. Without a length io.ReadAll grows more tightly
	// than a bytes.Buffer. The limit holds either way.
	in := http.MaxBytesReader(baseWriter(w), r.Body, limit)
	var body []byte
	var err error
	if n := r.ContentLength; n > 0 && n <= limit {
		buf := bytes.NewBuffer(make([]byte, 0, min(n, maxPresize)+bytes.MinRead))
		_, err = buf.ReadFrom(in)
		body = buf.Bytes()
	} else {
		body, err = io.ReadAll(in)
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return req, &rejection{http.StatusRequestEntityTooLarge, "body_too_large", "request body too large"}
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return req, &errBodyTimeout
		}
		return req, &rejection{http.StatusBadRequest, "bad_body", "cannot read the request body"}
	}
	if err := json.Unmarshal(body, &req.fields); err != nil || req.fields == nil {
		return req, &rejection{http.StatusBadRequest, "bad_json", "the body must be a JSON object"}
	}
	if json.Unmarshal(req.fields["model"], &req.model) != nil || req.model == "" {
		return req, &rejection{http.StatusBadRequest, "missing_model", `"model" must be a non-empty string`}
	}
	// A missing or odd "stream" means false; the provider validates it.
	_ = json.Unmarshal(req.fields["stream"], &req.stream)
	return req, nil
}

// maxUpstreamID bounds the provider's request ID kept in the metrics: the
// header comes from outside and could be megabytes long.
const maxUpstreamID = 128

// upstreamID returns the provider's X-Request-Id, cut to maxUpstreamID bytes
// at a rune boundary.
func upstreamID(h http.Header) string {
	id := h.Get("X-Request-Id")
	if len(id) <= maxUpstreamID {
		return id
	}
	// Back to the start of the rune the cut falls in, so no rune is split.
	end := maxUpstreamID
	for end > 0 && !utf8.RuneStart(id[end]) {
		end--
	}
	// A copy: a slice would keep the whole header alive in the metrics.
	return strings.Clone(id[:end])
}

// failure is an attempt after which the next target can be tried.
type failure struct {
	target     config.Target
	status     int // the status received, also when the failure came later; 0: no response
	reason     string
	class      string // the stable error class of the attempt
	upstreamID string // the provider's X-Request-Id, if any
	timeout    bool
	broken     bool          // no usable answer (network or timeout): wait before trying again
	retryAfter time.Duration // from the Retry-After header, 0 if absent
}

// response is a usable upstream response, whose first data is already read.
type response struct {
	*http.Response
	first  []byte
	eof    bool // the body ended with the first chunk
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func (r *response) close() {
	r.Body.Close()
	r.cancel(nil)
}

// retriable says whether another target could answer where this one did not.
// A 400 and the other client errors would fail everywhere, so they go back.
func retriable(status int) bool {
	switch status {
	case 401, 403, 404, 408, 429:
		return true
	}
	return status >= 500
}

// bodyCache keeps the encoded body of the last attempt of a request, with
// what it depends on, so that the next attempt can send it again.
type bodyCache struct {
	model string
	usage bool // stream_options added
	held  *heldBody
}

var errBodyReleased = errors.New("request body already released")

// heldBody is an encoded request body that can be let go of while the
// transport still holds the request: net/http keeps the outgoing request,
// with its Body and GetBody, until the response body ends. The transport
// reads the bytes only through bodyReaders, and each drops them once read.
type heldBody struct {
	size int64 // fixed: the Content-Length
	mu   sync.Mutex
	b    []byte
}

func newHeldBody(b []byte) *heldBody { return &heldBody{size: int64(len(b)), b: b} }

// open returns a new reader over the body. It is also the request's GetBody,
// which the transport uses to send the body again on a retry or a redirect;
// those only happen before a response is chosen, so before release.
func (h *heldBody) open() (io.ReadCloser, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.b == nil {
		return nil, errBodyReleased
	}
	return &bodyReader{b: h.b}, nil
}

// release lets go of the body. A reader still sending it keeps its own
// reference until it reaches the end, so a write in progress is not cut.
func (h *heldBody) release() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.b = nil
	h.mu.Unlock()
}

// bodyReader reads a body once and drops it at the end or on Close. The
// mutex is there because the transport may close the body from another
// goroutine than the one writing it.
type bodyReader struct {
	mu  sync.Mutex
	b   []byte
	off int
}

func (r *bodyReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.off >= len(r.b) {
		r.b = nil
		return 0, io.EOF
	}
	n := copy(p, r.b[r.off:])
	r.off += n
	if r.off == len(r.b) {
		r.b = nil // the next read finds off past the end: io.EOF
	}
	return n, nil
}

func (r *bodyReader) Close() error {
	r.mu.Lock()
	r.b = nil
	r.mu.Unlock()
	return nil
}

// send makes one attempt. It returns either a response or a failure. The body
// in cache is reused when the model and the decision on usage are the same.
func (p *Proxy) send(ctx context.Context, cfg *config.Config, target config.Target, req request, cache *bodyCache) (*response, *failure) {
	provider := cfg.Providers[target.Provider]
	fail := &failure{target: target}

	var key string
	if provider.APIKeyEnv != "" {
		if key = strings.TrimSpace(os.Getenv(provider.APIKeyEnv)); key == "" {
			fail.reason = "environment variable " + provider.APIKeyEnv + " is not set"
			fail.class = "missing_key"
			return nil, fail
		}
	}
	_, set := req.fields["stream_options"]
	usage := provider.IncludeUsage && req.stream && !set
	if cache.held == nil || cache.model != target.Model || cache.usage != usage {
		// The old body cannot be reused: let it go before encoding the new
		// one, so the two are not alive together.
		cache.held.release()
		*cache = bodyCache{}
		body, err := buildBody(req, target.Model, usage)
		if err != nil {
			fail.reason, fail.class = "cannot encode the request", "network"
			return nil, fail
		}
		*cache = bodyCache{model: target.Model, usage: usage, held: newHeldBody(body)}
	}
	held := cache.held

	// This timer covers only the wait for the headers: it is stopped as soon as
	// they arrive. The wait for the first data has its own, below.
	timeouts := cfg.TimeoutsFor(target.Provider)
	timeout := timeouts.Header
	if req.stream {
		timeout = timeouts.StreamHeader
	}
	ctx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(timeout, func() { cancel(errHeaderTimeout) })

	out, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.BaseURL+"/chat/completions", nil)
	var res *http.Response
	if err == nil {
		// Not bytes.NewReader: the request would keep the bytes in its Body
		// and GetBody for as long as the transport keeps the request.
		out.Body, err = held.open()
		out.GetBody, out.ContentLength = held.open, held.size
	}
	if err == nil {
		out.Header.Set("Content-Type", "application/json")
		if key != "" {
			out.Header.Set("Authorization", "Bearer "+key)
		}
		res, err = p.client.Do(out)
	}
	stopped := timer.Stop()
	if !stopped || err != nil {
		if res != nil {
			res.Body.Close()
		}
		fail.reason, fail.timeout = headerFailure(stopped, err, context.Cause(ctx))
		fail.class, fail.broken = "network", true
		if fail.timeout {
			fail.class = "timeout_header"
		}
		cancel(nil)
		return nil, fail
	}

	result := &response{Response: res, ctx: ctx, cancel: cancel}
	fail.status, fail.upstreamID = res.StatusCode, upstreamID(res.Header)
	if retriable(res.StatusCode) {
		fail.reason = strconv.Itoa(res.StatusCode)
		switch {
		case res.StatusCode == http.StatusTooManyRequests:
			fail.class = "rate_limited"
		case res.StatusCode >= 500:
			fail.class = "http_5xx"
		default:
			fail.class = "http_4xx"
		}
		fail.retryAfter = retryAfter(res.Header.Get("Retry-After"))
		// Drain a little so the connection can be reused. The body is not
		// kept: provider errors may contain account details.
		// A provider that stops in the middle of it must not hold up the
		// failover: cancelling closes the connection.
		drain := time.AfterFunc(errorBodyTimeout, func() { cancel(nil) })
		io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
		drain.Stop()
		result.close()
		return nil, fail
	}

	// Read up to the first data before anything is sent to the client: if the
	// provider breaks or stays silent here, the next target can still be tried.
	// In a stream, comments and blank lines are not data: they are held back.
	// The rule follows the type of the response, not what the client asked, and
	// an error status goes back to the client from its first byte.
	ok := res.StatusCode/100 == 2
	events := ok && isSSE(res.Header)
	timer = time.AfterFunc(timeouts.FirstData, func() { cancel(errFirstDataTimeout) })
	buf := make([]byte, bufferSize)
	n, found, limit := 0, false, false
	var scan sseScan
	for {
		var m int
		m, err = res.Body.Read(buf[n:])
		n += m
		if !events {
			found = n > 0
		} else {
			// The limit is on where the first data line starts, so the outcome
			// does not depend on how the bytes were split into reads. Past the
			// limit, only an incomplete line that started within it and may
			// still turn out to be "data:" is worth waiting for.
			i := scan.next(buf[:n])
			found = i >= 0 && i <= maxHeldBytes
			limit = !found && (i >= 0 || n > maxHeldBytes && !maybeData(buf[scan.line:n], scan.line))
		}
		if found || limit || err != nil {
			break
		}
		if n == len(buf) {
			buf = append(buf, make([]byte, min(n, maxHeldBytes+bufferSize-n))...)
		}
	}

	switch {
	case !timer.Stop():
		// As for the headers: once the timer has fired the request is
		// cancelled, even if some data arrived in the meantime.
		fail.reason, fail.timeout = errFirstDataTimeout.Error(), true
		fail.class, fail.broken = "timeout_first_data", true
	case found:
	case limit:
		fail.reason, fail.class, fail.broken = "no data before limit", "network", true
	case !errors.Is(err, io.EOF):
		fail.reason = "connection lost before the first byte: " + err.Error()
		fail.class, fail.broken = "network", true
	case ok:
		// A complete answer without data: not broken, so no cooldown.
		fail.reason, fail.class = "no data before end", "network"
	}
	if fail.reason != "" {
		result.close()
		return nil, fail
	}
	result.first, result.eof = buf[:n], errors.Is(err, io.EOF)
	return result, nil
}

// isSSE reports whether the response is a stream of server-sent events. Media
// types are case-insensitive and "text/event-stream-extra" is another type.
func isSSE(h http.Header) bool {
	v := h.Get("Content-Type")
	media, _, err := mime.ParseMediaType(v)
	if err != nil {
		media, _, _ = strings.Cut(v, ";")
		media = strings.TrimSpace(media)
	}
	return strings.EqualFold(media, "text/event-stream")
}

// bom is the UTF-8 byte order mark, which SSE allows at the start of a stream.
var bom = []byte("\uFEFF")

var dataField = []byte("data:")

// sseScan finds the first "data:" line of a stream that arrives in reads.
// Each byte is looked at once, apart from the first few of a line, which are
// looked at again while they could still be the start of "data:".
type sseScan struct {
	line    int  // start of the last incomplete line
	pos     int  // bytes before pos have been examined
	notData bool // the line at line is known not to be a "data:" line
}

// next returns the offset of the first "data:" line in b, the stream so far,
// or -1. Each call gets the bytes of the previous one plus those just read.
// In SSE a line ends at CR, LF or CRLF, and a BOM may open the stream.
func (s *sseScan) next(b []byte) int {
	for {
		if !s.notData {
			start, rest := s.line, b[s.line:]
			if start == 0 {
				if len(rest) < len(bom) && bytes.HasPrefix(bom, rest) {
					return -1 // maybe the start of a BOM
				}
				if bytes.HasPrefix(rest, bom) {
					start, rest = len(bom), rest[len(bom):]
				}
			}
			if bytes.HasPrefix(rest, dataField) {
				return start
			}
			if bytes.HasPrefix(dataField, rest) {
				return -1 // too short to tell, and without a line end
			}
			s.notData, s.pos = true, max(s.pos, start)
		}
		j := bytes.IndexAny(b[s.pos:], "\r\n")
		if j < 0 {
			s.pos = len(b)
			return -1
		}
		s.line = s.pos + j + 1
		s.pos, s.notData = s.line, false
	}
}

// maybeData reports whether the incomplete line b, which starts at offset
// line of the stream, starts within maxHeldBytes and may still become a
// "data:" line.
func maybeData(b []byte, line int) bool {
	if line == 0 {
		b = bytes.TrimPrefix(b, bom)
	}
	return line <= maxHeldBytes && bytes.HasPrefix(dataField, b)
}

// headerFailure classifies a failure of the wait for the headers. The timer
// may fire after the response has arrived but before it is stopped: then
// stopped is false and the attempt is a timeout even though err is nil.
func headerFailure(stopped bool, err error, cause error) (reason string, timeout bool) {
	if !stopped || errors.Is(cause, errHeaderTimeout) {
		return errHeaderTimeout.Error(), true
	}
	if err == nil {
		return "network error: unknown", false
	}
	return "network error: " + err.Error(), false
}

// buildBody sets the real model name and, if asked, stream_options.
func buildBody(req request, model string, includeUsage bool) ([]byte, error) {
	fields := make(map[string]json.RawMessage, len(req.fields)+1)
	for k, v := range req.fields {
		fields[k] = v
	}
	name, err := json.Marshal(model)
	if err != nil {
		return nil, err
	}
	fields["model"] = name
	if _, set := fields["stream_options"]; includeUsage && req.stream && !set {
		fields["stream_options"] = json.RawMessage(`{"include_usage":true}`)
	}
	return json.Marshal(fields)
}

// relay copies the upstream response to the client.
//
// From the first byte written here there is no failover any more: the status
// line and part of the answer are already at the client, and gluing the output
// of a second model to them would produce a corrupted response.
func (p *Proxy) relay(w http.ResponseWriter, r *http.Request, cfg *config.Config, target config.Target,
	req request, res *response, attempt metrics.Attempt, rec *metrics.Request) {
	defer res.close()

	for _, h := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	// The provider's ID has its own header: X-Request-Id is the gateway's.
	// The client gets the capped ID, the same one the metrics keep.
	attempt.UpstreamID = upstreamID(res.Header)
	if attempt.UpstreamID != "" {
		w.Header().Set("X-Upstream-Request-ID", attempt.UpstreamID)
	}
	rec.Status = res.StatusCode
	w.WriteHeader(res.StatusCode)

	// Only the last bytes are kept and parsed, for "usage" and for errors.
	var tail tailBuffer
	flusher := http.NewResponseController(w)
	chunk, eof := res.first, res.eof
	buf := make([]byte, bufferSize)
	var upstreamErr error
	left := false // a write to the client failed
	// The idle timer runs only during the reads: the time spent writing to a
	// slow client must not look like silence of the provider.
	idle := cfg.TimeoutsFor(target.Provider).Idle
	var timer *time.Timer
	if idle > 0 {
		timer = time.AfterFunc(idle, func() { res.cancel(errIdleTimeout) })
		timer.Stop()
		defer timer.Stop()
	}
	for {
		if len(chunk) > 0 {
			tail.add(chunk)
			if _, err := w.Write(chunk); err != nil {
				left = true
				break
			}
			if req.stream {
				// Send each chunk now instead of waiting for a full buffer.
				// The write may only have buffered: the flush is what finds
				// a client that is gone.
				if err := flusher.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
					left = true
					break
				}
			}
		}
		if eof {
			break
		}
		if timer != nil {
			timer.Reset(idle)
		}
		n, err := res.Body.Read(buf)
		if timer != nil {
			timer.Stop()
		}
		chunk = buf[:n]
		if errors.Is(err, io.EOF) {
			eof = true
		} else if err != nil {
			upstreamErr = err
			break
		}
	}

	attempt.Status, attempt.SSE = res.StatusCode, isSSE(res.Header)
	usage := tail.usage()
	attempt.PromptTokens, attempt.CompletionTokens = usage.Prompt, usage.Completion
	attempt.PromptKnown, attempt.CompletionKnown = usage.PromptKnown, usage.CompletionKnown
	attempt.UsageState = usage.state()
	attempt.Latency = time.Since(attempt.Time)
	// A context canceled after a complete answer says nothing: only a read
	// that failed because the client left makes it a cancel.
	clientLeft := left || upstreamErr != nil && r.Context().Err() != nil
	switch {
	case upstreamErr != nil && !clientLeft:
		attempt.Error, attempt.Class = "stream interrupted", "stream_interrupted"
		if errors.Is(context.Cause(res.ctx), errIdleTimeout) {
			attempt.Error, attempt.Class = errIdleTimeout.Error(), "timeout_idle"
		}
		rec.Outcome = metrics.OutcomeInterrupted
		p.cooldown(cfg, target, &failure{broken: true})
		p.addAttempt(rec, attempt)
		slog.Warn("upstream stream interrupted", "provider", target.Provider, "model", target.Model, "error", upstreamErr)
		// Abort the connection, so the client does not take a truncated
		// answer for a complete one.
		panic(http.ErrAbortHandler)
	case res.StatusCode < 300 && tail.streamError(isSSE(res.Header), !tail.trimmed):
		// An error inside a successful answer: it was forwarded as it is, so
		// the connection ends normally, but the attempt failed. That holds
		// even if the client then left.
		attempt.Error, attempt.Class = "upstream stream error", "stream_error"
		rec.Outcome = metrics.OutcomeInterrupted
		p.cooldown(cfg, target, &failure{broken: true})
		slog.Warn("upstream stream error", "provider", target.Provider, "model", target.Model)
	case clientLeft:
		// The client left: that says nothing about the provider. The class
		// keeps the attempt out of the usage coverage.
		attempt.Class, rec.Outcome = "canceled", metrics.OutcomeCanceled
	case res.StatusCode < 400:
		rec.Outcome = metrics.OutcomeSuccess
	default:
		// A client error the other targets would repeat, forwarded as it is.
		attempt.Class, rec.Outcome = "http_4xx", metrics.OutcomeUpstreamError
	}
	p.addAttempt(rec, attempt)
}

// cooldown skips the target for a while, depending on why it failed.
func (p *Proxy) cooldown(cfg *config.Config, target config.Target, f *failure) {
	var d time.Duration
	cause := router.CauseError
	switch {
	case f.status == http.StatusTooManyRequests:
		cause = router.CauseRateLimit
		if d = f.retryAfter; d == 0 {
			d = cfg.Cooldown.RateLimit
		}
	case f.status >= 500 || f.broken:
		d = cfg.Cooldown.Error
	}
	if d <= 0 {
		return
	}
	until := time.Now().Add(d)
	p.router.Cooldown(router.KeyOf(target), until, cause)
	p.metrics.Cooldown(target.Provider, target.Model, until)
}

// retryAfter reads the header, given in seconds or as an HTTP date.
func retryAfter(v string) time.Duration {
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// allFailed answers with a gateway error. Upstream statuses are not forwarded:
// a provider's 401 would look to the client like a wrong gateway key.
func (p *Proxy) allFailed(w http.ResponseWriter, rec *metrics.Request, failures []failure) {
	rateLimited, timeouts := 0, 0
	var reasons []string
	var wait time.Duration
	for _, f := range failures {
		reasons = append(reasons, fmt.Sprintf("%s/%s: %s", f.target.Provider, f.target.Model, f.reason))
		if f.timeout {
			timeouts++
		}
		if f.status == http.StatusTooManyRequests {
			rateLimited++
			if left := p.router.Remaining(router.KeyOf(f.target)); wait == 0 || left < wait {
				wait = left
			}
		}
	}
	status := http.StatusBadGateway
	switch len(failures) {
	case rateLimited:
		status = http.StatusTooManyRequests
		setRetryAfter(w, wait)
	case timeouts:
		status = http.StatusGatewayTimeout
	}
	rec.Outcome, rec.Status = metrics.OutcomeUpstreamError, status
	if len(failures) > 0 && timeouts == len(failures) {
		rec.Outcome = metrics.OutcomeTimeout
	}
	WriteError(w, status, "upstream_error", "all_targets_failed",
		"all upstream targets failed: "+strings.Join(reasons, "; "))
}

// WriteError answers in the OpenAI error format, which the SDKs understand.
func WriteError(w http.ResponseWriter, status int, kind, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{"message": message, "type": kind, "code": code},
	})
}
