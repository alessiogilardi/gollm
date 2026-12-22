package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alessiogilardi/gollm/internal/config"
	"github.com/alessiogilardi/gollm/internal/metrics"
	"github.com/alessiogilardi/gollm/internal/router"
)

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func yamlFor(upstream, alias, extra string) string {
	return fmt.Sprintf(`
providers:
  p: {base_url: %s, api_key_env: TEST_PROVIDER_KEY}
aliases:
  %s: {targets: [{provider: p, model: real}]}
%s`, upstream, alias, extra)
}

func setup(t *testing.T, config string) (*Server, *httptest.Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.yaml")
	writeConfig(t, path, config)
	s, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts, path
}

func get(t *testing.T, url, key string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestEndpoints(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "provider-secret")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor("http://up.test", "fast", "server: {api_key_env: TEST_GATEWAY_KEY}"))

	if code, body := get(t, ts.URL+"/healthz", ""); code != 200 || strings.TrimSpace(body) != `{"status":"ok"}` {
		t.Errorf("healthz: %d %s", code, body)
	}
	for _, key := range []string{"", "wrong"} {
		if code, _ := get(t, ts.URL+"/v1/models", key); code != 401 {
			t.Errorf("models with key %q: %d", key, code)
		}
	}
	code, body := get(t, ts.URL+"/v1/models", "gateway-secret")
	var models struct {
		Object string
		Data   []struct{ ID, Object string }
	}
	if err := json.Unmarshal([]byte(body), &models); err != nil || code != 200 ||
		models.Object != "list" || len(models.Data) != 1 || models.Data[0].ID != "fast" {
		t.Errorf("models: %d %s", code, body)
	}
	res, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{}`))
	if err != nil || res.StatusCode != 401 {
		t.Errorf("chat without key: %v %v", res, err)
	}
	res.Body.Close()

	// Open endpoints never show secrets.
	for _, path := range []string{"/", "/stats", "/metrics"} {
		code, body := get(t, ts.URL+path, "")
		if code != 200 || strings.Contains(body, "secret") {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if _, body := get(t, ts.URL+"/stats", ""); !strings.Contains(body, `"key_set":true`) {
		t.Errorf("stats: %s", body)
	}
	if code, _ := get(t, ts.URL+"/nope", ""); code != 404 {
		t.Errorf("unknown path: %d", code)
	}
}

func TestBodyLimit(t *testing.T) {
	_, ts, _ := setup(t, yamlFor("http://up.test", "fast", "server: {max_body_bytes: 10}"))
	res, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"fast"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	// res.Close: net/http closes the connection after an oversized body
	// instead of draining it, even behind the tracking writer.
	if res.StatusCode != 413 || !res.Close {
		t.Errorf("status = %d, close = %v", res.StatusCode, res.Close)
	}
}

func TestMissingGatewayKeyIsAnError(t *testing.T) {
	t.Setenv("TEST_GATEWAY_KEY", "")
	path := filepath.Join(t.TempDir(), "c.yaml")
	writeConfig(t, path, "server: {api_key_env: TEST_GATEWAY_KEY}\n")
	// Starting anyway would silently leave the gateway open.
	if _, err := New(path); err == nil {
		t.Fatal("expected an error")
	}
}

func TestReload(t *testing.T) {
	s, ts, path := setup(t, yamlFor("http://up.test", "old", ""))

	writeConfig(t, path, yamlFor("http://up.test", "new", ""))
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, body := get(t, ts.URL+"/v1/models", ""); !strings.Contains(body, `"new"`) || strings.Contains(body, `"old"`) {
		t.Errorf("after reload: %s", body)
	}

	writeConfig(t, path, "not: [valid")
	if err := s.Reload(); err == nil {
		t.Fatal("expected an error")
	}
	if _, body := get(t, ts.URL+"/v1/models", ""); !strings.Contains(body, `"new"`) {
		t.Errorf("a broken file must keep the previous config: %s", body)
	}
}

func TestReloadDoesNotInterruptStreams(t *testing.T) {
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "data: one\n")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "data: two\n")
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	s, ts, path := setup(t, yamlFor(up.URL, "fast", ""))

	res, err := http.Post(ts.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"fast","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	br := bufio.NewReader(res.Body)
	if line, _ := br.ReadString('\n'); line != "data: one\n" {
		t.Fatalf("first = %q", line)
	}
	writeConfig(t, path, yamlFor("http://gone.test", "other", ""))
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	close(release)
	if rest, err := io.ReadAll(br); err != nil || string(rest) != "data: two\n" {
		t.Errorf("rest = %q %v", rest, err)
	}
}

// statsView is the part of /stats the tracking tests read.
type statsView struct {
	Service struct {
		Inflight int64            `json:"inflight"`
		Outcomes map[string]int64 `json:"outcomes"`
	} `json:"service"`
	Requests []struct {
		ID          string            `json:"id"`
		Outcome     string            `json:"outcome"`
		Status      int               `json:"status"`
		Reason      string            `json:"reason"`
		Client      string            `json:"client"`
		FirstByteMS *int64            `json:"first_byte_ms"`
		Attempts    []json.RawMessage `json:"attempts"`
	} `json:"requests"`
}

var outcomes = map[string]bool{
	"success": true, "rejected": true, "upstream_error": true,
	"timeout": true, "canceled": true, "interrupted": true,
}

// readStats waits until /stats holds n requests, none in flight, and checks
// that every recorded outcome is a known one.
func readStats(t *testing.T, base string, n int) statsView {
	t.Helper()
	return readStatsWith(t, base, "", n)
}

// readStatsWith is readStats for a /stats that needs key.
func readStatsWith(t *testing.T, base, key string, n int) statsView {
	t.Helper()
	var st statsView
	for deadline := time.Now().Add(2 * time.Second); ; {
		_, body := get(t, base+"/stats", key)
		st = statsView{}
		if err := json.Unmarshal([]byte(body), &st); err != nil {
			t.Fatal(err)
		}
		if (len(st.Requests) >= n && st.Service.Inflight == 0) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(st.Requests) != n {
		t.Fatalf("requests = %d, want %d", len(st.Requests), n)
	}
	for o := range st.Service.Outcomes {
		if !outcomes[o] {
			t.Errorf("unknown outcome %q in %v", o, st.Service.Outcomes)
		}
	}
	for _, r := range st.Requests {
		if !outcomes[r.Outcome] {
			t.Errorf("request %s has outcome %q", r.ID, r.Outcome)
		}
	}
	return st
}

func chat(t *testing.T, base, key, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

func okUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"x","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	t.Cleanup(up.Close)
	return up
}

var hexID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestRequestIDHeader(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", "server: {api_key_env: TEST_GATEWAY_KEY}"))

	cases := []struct {
		name, key, body string
		status          int
	}{
		{"success", "gateway-secret", `{"model":"fast"}`, 200},
		{"unknown model", "gateway-secret", `{"model":"nope"}`, 404},
		{"wrong key", "wrong", `{"model":"fast"}`, 401},
	}
	for i, c := range cases {
		res, _ := chat(t, ts.URL, c.key, c.body)
		id := res.Header.Get("X-Request-ID")
		if res.StatusCode != c.status || !hexID.MatchString(id) {
			t.Errorf("%s: status %d, X-Request-ID %q", c.name, res.StatusCode, id)
		}
		if st := readStats(t, ts.URL, i+1); st.Requests[0].ID != id {
			t.Errorf("%s: header %q, latest request %q", c.name, id, st.Requests[0].ID)
		}
	}
}

func TestAuthRejectionTracked(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", "server: {api_key_env: TEST_GATEWAY_KEY}"))
	if res, _ := chat(t, ts.URL, "wrong", `{"model":"fast"}`); res.StatusCode != 401 {
		t.Fatalf("status = %d", res.StatusCode)
	}
	st := readStats(t, ts.URL, 1)
	if r := st.Requests[0]; st.Service.Outcomes["rejected"] != 1 || r.Status != 401 ||
		r.Reason != "invalid_api_key" || len(r.Attempts) != 0 {
		t.Errorf("stats = %+v", st)
	}
}

func TestInterruptedIsFinishedOnce(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: a\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	s, ts, _ := setup(t, yamlFor(up.URL, "fast", ""))
	var log bytes.Buffer
	s.SetAccessLog(slog.New(slog.NewTextHandler(&log, nil)))

	res, err := http.Post(ts.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"fast","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(res.Body)
	res.Body.Close()
	st := readStats(t, ts.URL, 1)
	if st.Requests[0].Outcome != "interrupted" || st.Service.Inflight != 0 || st.Service.Outcomes["interrupted"] != 1 {
		t.Errorf("stats = %+v", st)
	}
	// The line is written although the handler aborts.
	ts.Close()
	if out := log.String(); strings.Count(out, "msg=request") != 1 || !strings.Contains(out, "outcome=interrupted") {
		t.Errorf("log = %q", out)
	}
}

func TestModelsNotTracked(t *testing.T) {
	_, ts, _ := setup(t, yamlFor("http://up.test", "fast", ""))
	if code, _ := get(t, ts.URL+"/v1/models", ""); code != 200 {
		t.Fatalf("models: %d", code)
	}
	readStats(t, ts.URL, 0)
}

func TestFirstByteOnAnyBody(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", "server: {api_key_env: TEST_GATEWAY_KEY}"))
	for i, c := range []struct{ key, body string }{
		{"gateway-secret", `{"model":"fast"}`},
		{"gateway-secret", `{"model":"nope"}`},
		{"wrong", `{"model":"fast"}`},
	} {
		chat(t, ts.URL, c.key, c.body)
		if st := readStats(t, ts.URL, i+1); st.Requests[0].FirstByteMS == nil {
			t.Errorf("request %d (%+v): first_byte_ms is null", i, st.Requests[0])
		}
	}
}

func TestNoFirstByteWhenClientLeavesEarly(t *testing.T) {
	arrived := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) // so the server notices the gateway leaving
		close(arrived)
		<-r.Context().Done()
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", ""))

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/v1/chat/completions", strings.NewReader(`{"model":"fast"}`))
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	st := readStats(t, ts.URL, 1)
	if r := st.Requests[0]; r.Outcome != "canceled" || r.FirstByteMS != nil {
		t.Errorf("request = %+v", r)
	}
}

func wantMetrics(t *testing.T, base string, series ...string) string {
	t.Helper()
	_, body := get(t, base+"/metrics", "")
	for _, want := range series {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	return body
}

func TestPassthroughLabel(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", ""))
	chat(t, ts.URL, "", `{"model":"p/real"}`)
	readStats(t, ts.URL, 1)
	body := wantMetrics(t, ts.URL, `gollm_client_requests_total{alias="_passthrough",outcome="upstream_error"} 1`)
	if strings.Contains(body, "gollm_failovers_total{") {
		t.Errorf("passthrough must not fail over:\n%s", body)
	}
}

func TestAliasLabelsSurviveReload(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	up := okUpstream(t)
	s, ts, path := setup(t, yamlFor(up.URL, "a", ""))
	chat(t, ts.URL, "", `{"model":"a"}`)
	readStats(t, ts.URL, 1)

	writeConfig(t, path, yamlFor(up.URL, "b", ""))
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	chat(t, ts.URL, "", `{"model":"b"}`)
	readStats(t, ts.URL, 2)
	wantMetrics(t, ts.URL,
		`gollm_client_requests_total{alias="a",outcome="success"} 1`,
		`gollm_client_requests_total{alias="b",outcome="success"} 1`)
}

// wantTypes checks that obj has every field of want, with the JSON type named.
func wantTypes(t *testing.T, where string, obj any, want map[string]string) {
	t.Helper()
	m, ok := obj.(map[string]any)
	if !ok {
		t.Errorf("%s is %T, want an object", where, obj)
		return
	}
	for name, typ := range want {
		var got string
		switch m[name].(type) {
		case string:
			got = "string"
		case float64:
			got = "number"
		case bool:
			got = "bool"
		case []any:
			got = "array"
		}
		if got != typ {
			t.Errorf("%s.%s = %#v, want %s", where, name, m[name], typ)
		}
	}
}

// The fields and types /stats had before request tracking.
func TestStatsKeepsOldFields(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), `"limited"`) {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	// The first target answers 429, so that the fields left out when empty
	// (alias, error, last_cooldown_until, rate_limits) are all there.
	_, ts, _ := setup(t, fmt.Sprintf(`
providers:
  p: {base_url: %s, api_key_env: TEST_PROVIDER_KEY}
aliases:
  fast: {failover: true, targets: [{provider: p, model: limited}, {provider: p, model: real}]}
`, up.URL))
	if res, body := chat(t, ts.URL, "", `{"model":"fast"}`); res.StatusCode != 200 {
		t.Fatalf("chat: %d %s", res.StatusCode, body)
	}
	readStats(t, ts.URL, 1)

	_, body := get(t, ts.URL+"/stats", "")
	var st map[string]any
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	wantTypes(t, "stats", st, map[string]string{
		"uptime_seconds": "number", "providers": "array",
		"targets": "array", "recent": "array", "rate_limits": "array",
	})
	// first returns the first element of an array that must not be empty.
	first := func(name string) any {
		list, _ := st[name].([]any)
		if len(list) == 0 {
			t.Fatalf("%s is empty: %s", name, body)
		}
		return list[0]
	}
	wantTypes(t, "providers[0]", first("providers"), map[string]string{"name": "string", "key_set": "bool"})
	// targets are sorted by model: limited comes first.
	wantTypes(t, "targets[0]", first("targets"), map[string]string{
		"provider": "string", "model": "string", "requests": "number", "errors": "number",
		"rate_limited": "number", "prompt_tokens": "number", "completion_tokens": "number",
		"latency_avg_ms": "number", "latency_p95_ms": "number", "last_cooldown_until": "string",
	})
	attempt := map[string]string{
		"time": "string", "alias": "string", "provider": "string", "model": "string",
		"stream": "bool", "status": "number", "latency_ms": "number",
		"prompt_tokens": "number", "completion_tokens": "number",
	}
	wantTypes(t, "recent[0]", first("recent"), attempt)
	attempt["error"] = "string"
	wantTypes(t, "rate_limits[0]", first("rate_limits"), attempt)
}

// Readers of /stats and /metrics must not race with the requests they count.
func TestStatsUnderLoad(t *testing.T) {
	const writers, each, readers = 50, 20, 5
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", ""))
	// Keep the connections, or the loops would run out of local ports.
	transport := &http.Transport{MaxIdleConnsPerHost: writers + readers}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}

	// drain reads a whole response; t.Fatal is not allowed off the test goroutine.
	drain := func(res *http.Response, err error) (int, []byte) {
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Error(err)
		}
		return res.StatusCode, body
	}

	done := make(chan struct{})
	var reading, writing sync.WaitGroup
	for range readers {
		reading.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if code, body := drain(client.Get(ts.URL + "/stats")); code != 200 || !json.Valid(body) {
					t.Errorf("stats: %d %s", code, body)
					return
				}
				if code, body := drain(client.Get(ts.URL + "/metrics")); code != 200 {
					t.Errorf("metrics: %d %s", code, body)
					return
				}
			}
		})
	}
	// An alias, a passthrough name and a local rejection.
	models := []struct {
		name   string
		status int
	}{{"fast", 200}, {"p/real", 200}, {"nope", 404}}
	for i := range writers {
		writing.Go(func() {
			for j := range each {
				m := models[(i+j)%len(models)]
				code, _ := drain(client.Post(ts.URL+"/v1/chat/completions", "application/json",
					strings.NewReader(`{"model":"`+m.name+`"}`)))
				if code != m.status {
					t.Errorf("%s: status %d, want %d", m.name, code, m.status)
					return
				}
			}
		})
	}
	writing.Wait()
	close(done)
	reading.Wait()

	// The registry keeps the last 100 requests.
	st := readStats(t, ts.URL, 100)
	var total int64
	for _, n := range st.Service.Outcomes {
		total += n
	}
	if st.Service.Inflight != 0 || total != writers*each {
		t.Errorf("inflight = %d, outcomes = %v (sum %d)", st.Service.Inflight, st.Service.Outcomes, total)
	}
}

// guideCase sends one request whose first target answers 429 and whose second
// answers 200. It closes the server, so that every handler has returned.
func guideCase(t *testing.T, configure func(*Server)) {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); strings.Contains(string(body), `"limited"`) {
			w.Header().Set("X-Request-Id", "up-429")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"secret-answer"}}]}`)
	}))
	t.Cleanup(up.Close)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	s, ts, _ := setup(t, fmt.Sprintf(`
providers:
  p: {base_url: %s, api_key_env: TEST_PROVIDER_KEY}
aliases:
  fast: {failover: true, targets: [{provider: p, model: limited}, {provider: p, model: real}]}
`, up.URL))
	configure(s)
	res, body := chat(t, ts.URL, "", `{"model":"fast","messages":[{"role":"user","content":"secret-prompt"}]}`)
	if res.StatusCode != 200 {
		t.Fatalf("chat: %d %s", res.StatusCode, body)
	}
	ts.Close()
}

func TestAccessLogLine(t *testing.T) {
	var buf bytes.Buffer
	guideCase(t, func(s *Server) { s.SetAccessLog(slog.New(slog.NewJSONHandler(&buf, nil))) })

	out := buf.String()
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("want one line, got %q", out)
	}
	if strings.Contains(out, "secret-") {
		t.Errorf("content in the log: %s", out)
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "alias", "client", "outcome", "status", "duration_ms", "first_byte_ms", "attempts"} {
		if _, ok := line[key]; !ok {
			t.Errorf("no %q in %s", key, out)
		}
	}
	if line["msg"] != "request" || line["alias"] != "fast" || line["outcome"] != "success" ||
		line["status"] != 200.0 || line["attempts"] != 2.0 {
		t.Errorf("line = %s", out)
	}
	first, _ := line["attempt.1"].(map[string]any)
	if first["class"] != "rate_limited" || first["provider"] != "p" || first["model"] != "limited" ||
		first["status"] != 429.0 || first["upstream_id"] != "up-429" {
		t.Errorf("attempt.1 = %v", first)
	}
	if second, _ := line["attempt.2"].(map[string]any); second["model"] != "real" || second["status"] != 200.0 {
		t.Errorf("attempt.2 = %v", line["attempt.2"])
	}
}

func TestAccessLogOff(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	guideCase(t, func(*Server) {})
	if strings.Contains(buf.String(), "msg=request") {
		t.Errorf("logged without SetAccessLog: %s", buf.String())
	}
}

// The text handler, the one gollmd uses, must print the number and not the
// address of the *int64.
func TestAccessLogFirstByte(t *testing.T) {
	ms := int64(7)
	for want, rec := range map[string]*metrics.Request{
		"first_byte_ms=7 ":     {FirstByteMS: &ms},
		"first_byte_ms=<nil> ": {},
	} {
		var buf bytes.Buffer
		logRequest(slog.New(slog.NewTextHandler(&buf, nil)), rec)
		if !strings.Contains(buf.String(), want) {
			t.Errorf("want %q in %s", want, buf.String())
		}
	}
}

func TestDashboardSections(t *testing.T) {
	_, hs, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", ""))
	status, page := get(t, hs.URL+"/", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	for _, id := range []string{`id="service"`, `id="requests"`, `id="clients"`, "Applicazioni"} {
		if !strings.Contains(page, id) {
			t.Errorf("page does not contain %s", id)
		}
	}
	if regexp.MustCompile(`\.innerHTML\s*=`).MatchString(page) {
		t.Error("page assigns innerHTML: client data must go through textContent")
	}
	// The login for a protected /stats.
	for _, want := range []string{`<form id="login"`, `type="password"`, "Accedi", `"gollmd-key"`,
		"sessionStorage", `"Bearer "`, "401",
		// A client named "constructor" must not resolve a prototype property.
		"Object.hasOwn(clientNames"} {
		if !strings.Contains(page, want) {
			t.Errorf("page does not contain %s", want)
		}
	}
}

// failingWriter writes nothing.
type failingWriter struct{ http.ResponseWriter }

func (failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestNoFirstByteWhenWriteFails(t *testing.T) {
	rec := &metrics.Request{Time: time.Now().Add(-time.Millisecond)}
	tw := &trackingWriter{ResponseWriter: failingWriter{httptest.NewRecorder()}, rec: rec}
	if _, err := tw.Write([]byte("x")); err == nil {
		t.Fatal("the write must fail")
	}
	if rec.FirstByte != 0 {
		t.Errorf("first byte = %v after a failed write", rec.FirstByte)
	}
}

// A handler that panics with its own value did not succeed.
func TestPanicIsNoSuccess(t *testing.T) {
	for _, c := range []struct {
		name   string
		cancel bool
		want   metrics.Outcome
	}{
		{"live", false, metrics.OutcomeInterrupted},
		{"client gone", true, metrics.OutcomeCanceled},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, _ := setup(t, yamlFor("http://up.test", "fast", ""))
			h := s.track(func(http.ResponseWriter, *http.Request) { panic("boom") })
			ctx, cancel := context.WithCancel(context.Background())
			if c.cancel {
				cancel()
			}
			defer cancel()
			func() {
				defer func() {
					if p := recover(); p != "boom" {
						t.Errorf("recovered %v, want the handler's panic", p)
					}
				}()
				h(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", nil))
			}()
			if got := s.metrics.Snapshot().Requests[0].Outcome; got != c.want {
				t.Errorf("outcome = %s, want %s", got, c.want)
			}
		})
	}
}

// heldUpstream streams one event, then holds the response until the test sends
// on release (which ends exactly one stream) or the gateway goes away.
func heldUpstream(t *testing.T) (up *httptest.Server, release chan struct{}, calls *atomic.Int64) {
	t.Helper()
	release, calls = make(chan struct{}), new(atomic.Int64)
	up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.Copy(io.Discard, r.Body) // so the server notices the gateway leaving
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			io.WriteString(w, "data: two\n\n")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(up.Close)
	return up, release, calls
}

// startStream opens a streaming request and waits for its first event, so the
// request is known to be admitted. It ends with the test at the latest.
func startStream(t *testing.T, base, key string) (*bufio.Reader, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "POST", base+"/v1/chat/completions",
		strings.NewReader(`{"model":"fast","stream":true}`))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	br := bufio.NewReader(res.Body)
	if line, err := br.ReadString('\n'); res.StatusCode != 200 || line != "data: one\n" {
		t.Fatalf("stream: status %d, first line %q %v", res.StatusCode, line, err)
	}
	return br, cancel
}

// waitAdmitted waits until the gauge reads n: a slot is freed when the handler
// returns, which can be after the client has seen the end of the response.
func waitAdmitted(t *testing.T, base string, n int) {
	t.Helper()
	want := fmt.Sprintf("\ngollm_admitted_requests %d\n", n)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		_, body := get(t, base+"/metrics", "")
		if strings.Contains(body, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("admitted requests never became %d:\n%s", n, body)
		}
	}
}

func wantBusy(t *testing.T, res *http.Response, body string) {
	t.Helper()
	var e struct{ Error struct{ Type, Code string } }
	if err := json.Unmarshal([]byte(body), &e); err != nil || res.StatusCode != 503 ||
		res.Header.Get("Retry-After") != "1" || e.Error.Type != "server_error" || e.Error.Code != "gateway_busy" {
		t.Errorf("want 503 gateway_busy: %d, Retry-After %q, %s", res.StatusCode, res.Header.Get("Retry-After"), body)
	}
}

func TestBusyIsImmediate(t *testing.T) {
	up, _, calls := heldUpstream(t)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", "server: {max_concurrent: 2}"))
	startStream(t, ts.URL, "")
	startStream(t, ts.URL, "")

	start := time.Now()
	res, body := chat(t, ts.URL, "", `{"model":"fast","stream":true}`)
	if d := time.Since(start); d >= 100*time.Millisecond {
		t.Errorf("rejected after %v", d)
	}
	wantBusy(t, res, body)
	if n := calls.Load(); n != 2 {
		t.Errorf("upstream calls = %d, want 2", n)
	}
	if code, _ := get(t, ts.URL+"/healthz", ""); code != 200 {
		t.Errorf("healthz: %d", code)
	}
	_, body = get(t, ts.URL+"/stats", "")
	var st statsView
	if err := json.Unmarshal([]byte(body), &st); err != nil || len(st.Requests) != 1 {
		t.Fatalf("stats: %v %s", err, body)
	}
	if r := st.Requests[0]; r.Outcome != "rejected" || r.Status != 503 || r.Reason != "gateway_busy" || len(r.Attempts) != 0 {
		t.Errorf("request = %+v", r)
	}
	waitAdmitted(t, ts.URL, 2)
}

func TestCancelFreesSlot(t *testing.T) {
	up, _, _ := heldUpstream(t)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", "server: {max_concurrent: 2}"))
	_, cancel := startStream(t, ts.URL, "")
	startStream(t, ts.URL, "")

	cancel()
	waitAdmitted(t, ts.URL, 1)
	startStream(t, ts.URL, "")
}

func TestErrorsFreeSlot(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(body), `"hang"`):
			<-r.Context().Done()
		case strings.Contains(string(body), `"cut"`):
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: a\n\n")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"choices":[]}`)
		}
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", "server: {max_concurrent: 1}\ntimeouts: {header: 100ms}"))

	for i, body := range []string{`{"model":`, `{"model":"p/hang"}`, `{"model":"p/cut","stream":true}`} {
		res, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		io.ReadAll(res.Body) // fails for the interrupted stream
		res.Body.Close()
		if want := []int{400, 504, 200}[i]; res.StatusCode != want {
			t.Errorf("%s: status %d, want %d", body, res.StatusCode, want)
		}
		waitAdmitted(t, ts.URL, 0)
		if res, out := chat(t, ts.URL, "", `{"model":"fast"}`); res.StatusCode != 200 {
			t.Errorf("after %s: %d %s", body, res.StatusCode, out)
		}
		waitAdmitted(t, ts.URL, 0)
	}
}

func TestUnauthorizedDoesNotTakeSlot(t *testing.T) {
	up, _, _ := heldUpstream(t)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", "server: {api_key_env: TEST_GATEWAY_KEY, max_concurrent: 1}"))
	startStream(t, ts.URL, "gateway-secret")

	if res, body := chat(t, ts.URL, "wrong", `{"model":"fast"}`); res.StatusCode != 401 {
		t.Errorf("status %d, want 401: %s", res.StatusCode, body)
	}
	waitAdmitted(t, ts.URL, 1)
}

func TestLimitLoweredByReload(t *testing.T) {
	up, release, _ := heldUpstream(t)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	s, ts, path := setup(t, yamlFor(up.URL, "fast", "server: {max_concurrent: 3}"))
	var streams []*bufio.Reader
	for range 3 {
		br, _ := startStream(t, ts.URL, "")
		streams = append(streams, br)
	}

	writeConfig(t, path, yamlFor(up.URL, "fast", "server: {max_concurrent: 1}"))
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	for active := 3; active > 0; active-- {
		res, body := chat(t, ts.URL, "", `{"model":"fast","stream":true}`)
		wantBusy(t, res, body)
		release <- struct{}{}
		waitAdmitted(t, ts.URL, active-1)
	}
	for _, br := range streams {
		if rest, err := io.ReadAll(br); err != nil || string(rest) != "\ndata: two\n\n" {
			t.Errorf("rest = %q %v", rest, err)
		}
	}
	startStream(t, ts.URL, "")
}

// stalledUpload sends the headers of a chat request and half its body, then
// stops. It returns the response, read whole, and how long it took.
func stalledUpload(t *testing.T, base, key string) (*http.Response, string, net.Conn, time.Duration) {
	t.Helper()
	return stalledRequest(t, base, "POST /v1/chat/completions", key)
}

// stalledRequest is stalledUpload for any method and path.
func stalledRequest(t *testing.T, base, route, key string) (*http.Response, string, net.Conn, time.Duration) {
	t.Helper()
	const body = `{"model":"fast","messages":[]}`
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	auth := ""
	if key != "" {
		auth = "Authorization: Bearer " + key + "\r\n"
	}
	started := time.Now()
	fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: x\r\n%sContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s",
		route, auth, len(body), body[:len(body)/2])
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("no response: %v", err)
	}
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(out), &bufferedConn{conn, br}, time.Since(started)
}

// bufferedConn reads through the reader that read the response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// wantClosedWithin checks that the gateway closes conn within d.
func wantClosedWithin(t *testing.T, conn net.Conn, d time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	if n, err := conn.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("connection still open after %v: %d %v", d, n, err)
	}
}

func TestSlowBodyReleasesSlot(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "fast", "server: {max_concurrent: 1, body_timeout: 100ms}"))
	res, body, conn, d := stalledUpload(t, ts.URL, "")
	var e struct{ Error struct{ Type, Code string } }
	if err := json.Unmarshal([]byte(body), &e); err != nil || res.StatusCode != 408 || e.Error.Code != "body_timeout" {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if d > time.Second {
		t.Errorf("answered after %v", d)
	}
	wantClosedWithin(t, conn, 2*time.Second)
	waitAdmitted(t, ts.URL, 0)
	if res, out := chat(t, ts.URL, "", `{"model":"fast"}`); res.StatusCode != 200 {
		t.Errorf("next request: %d %s", res.StatusCode, out)
	}
	_, out := get(t, ts.URL+"/stats", "")
	var st statsView
	if err := json.Unmarshal([]byte(out), &st); err != nil || len(st.Requests) != 2 {
		t.Fatalf("stats: %v %s", err, out)
	}
	// Most recent first.
	if r := st.Requests[1]; r.Outcome != "rejected" || r.Status != 408 || r.Reason != "body_timeout" {
		t.Errorf("request = %+v", r)
	}
}

// A refusal that comes before the body is read reaches a client still
// uploading at once, not after its upload or body_timeout; the connection is
// then closed within body_timeout.
func TestEarlyRefusalsDoNotWaitForBody(t *testing.T) {
	up, _, _ := heldUpstream(t)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, yamlFor(up.URL, "fast",
		"server: {api_key_env: TEST_GATEWAY_KEY, max_concurrent: 1, body_timeout: 1500ms}"))

	res, body, conn, d := stalledUpload(t, ts.URL, "wrong")
	if res.StatusCode != 401 || !strings.Contains(body, "invalid_api_key") {
		t.Errorf("want 401: %d %s", res.StatusCode, body)
	}
	if d > 500*time.Millisecond {
		t.Errorf("401 after %v", d)
	}
	wantClosedWithin(t, conn, 3*time.Second)

	startStream(t, ts.URL, "gateway-secret")
	res, body, conn, d = stalledUpload(t, ts.URL, "gateway-secret")
	wantBusy(t, res, body)
	if d > 500*time.Millisecond {
		t.Errorf("503 after %v", d)
	}
	wantClosedWithin(t, conn, 3*time.Second)
}

// /stats shows the router's cooldowns, not the last one the metrics saw.
func TestStatsCooldownActive(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, _ := io.ReadAll(r.Body); !strings.Contains(string(body), `"real"`) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	s, ts, _ := setup(t, fmt.Sprintf(`
providers:
  p: {base_url: %s, api_key_env: TEST_PROVIDER_KEY}
aliases:
  fast: {failover: true, targets: [{provider: p, model: limited}, {provider: p, model: real}]}
`, up.URL))
	chat(t, ts.URL, "", `{"model":"fast"}`)
	// A client may name the aggregated row itself: it still shows no cooldown.
	chat(t, ts.URL, "", `{"model":"p/_other"}`)
	readStats(t, ts.URL, 2)

	_, body := get(t, ts.URL+"/stats", "")
	var st struct {
		Targets []map[string]any `json:"targets"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	rows := map[any]map[string]any{}
	for _, row := range st.Targets {
		rows[row["model"]] = row
	}
	want, ok := s.router.Cooldowns()[router.Key{Provider: "p", Model: "limited"}]
	if !ok {
		t.Fatal("the router has no cooldown for p/limited")
	}
	until, _ := rows["limited"]["cooldown_until"].(string)
	got, err := time.Parse(time.RFC3339Nano, until)
	if rows["limited"]["cooldown_active"] != true || err != nil || got.Unix() != want.Unix() {
		t.Errorf("limited = %v, want an active cooldown until %v", rows["limited"], want)
	}
	for _, model := range []string{"real", "_other"} {
		row := rows[model]
		if row == nil || row["cooldown_active"] != false || row["cooldown_until"] != nil {
			t.Errorf("%s = %v, want no active cooldown", model, row)
		}
	}
}

const clientsConfig = "server: {api_key_env: TEST_GATEWAY_KEY, clients: {app1: TEST_CLIENT_KEY1, app2: TEST_CLIENT_KEY2}}"

func setClientKeys(t *testing.T, gateway, key1, key2 string) {
	t.Helper()
	t.Setenv("TEST_PROVIDER_KEY", "k")
	t.Setenv("TEST_GATEWAY_KEY", gateway)
	t.Setenv("TEST_CLIENT_KEY1", key1)
	t.Setenv("TEST_CLIENT_KEY2", key2)
}

func TestDuplicateSecretsRejected(t *testing.T) {
	cases := []struct {
		name, gateway, key1, key2 string
		vars                      []string
	}{
		{"two clients", "gw-secret", "dup-secret", "dup-secret", []string{"TEST_CLIENT_KEY1", "TEST_CLIENT_KEY2"}},
		{"client and gateway", "dup-secret", "dup-secret", "other-secret", []string{"TEST_CLIENT_KEY1", "TEST_GATEWAY_KEY"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantErr := func(err error) {
				t.Helper()
				if err == nil {
					t.Fatal("expected an error")
				}
				for _, v := range c.vars {
					if !strings.Contains(err.Error(), v) {
						t.Errorf("error %q does not name %s", err, v)
					}
				}
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("error %q shows a value", err)
				}
			}
			setClientKeys(t, c.gateway, c.key1, c.key2)
			path := filepath.Join(t.TempDir(), "c.yaml")
			writeConfig(t, path, yamlFor("http://up.test", "fast", clientsConfig))
			_, err := New(path)
			wantErr(err)

			// A reload into the same state fails and keeps the previous config.
			writeConfig(t, path, yamlFor("http://up.test", "old", "server: {api_key_env: TEST_GATEWAY_KEY}"))
			s, err := New(path)
			if err != nil {
				t.Fatal(err)
			}
			writeConfig(t, path, yamlFor("http://up.test", "new", clientsConfig))
			wantErr(s.Reload())
			if _, ok := s.Config().Aliases["old"]; !ok || len(s.Config().Server.Clients) != 0 {
				t.Errorf("a failed reload changed the config: %+v", s.Config())
			}
		})
	}
}

func TestEmptyClientKeyFails(t *testing.T) {
	setClientKeys(t, "gw-secret", "", "two-secret")
	path := filepath.Join(t.TempDir(), "c.yaml")
	writeConfig(t, path, yamlFor("http://up.test", "fast", clientsConfig))
	if _, err := New(path); err == nil || !strings.Contains(err.Error(), "TEST_CLIENT_KEY1") {
		t.Fatalf("err = %v, want one naming TEST_CLIENT_KEY1", err)
	}
}

func TestClientNames(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "x", clientsConfig))

	cases := []struct {
		key, client string
		status      int
	}{
		{"one-secret", "app1", 200},
		{"two-secret", "app2", 200},
		{"gw-secret", "", 200},
		{"unknown-secret", "", 401},
		{"", "", 401},
	}
	for i, c := range cases {
		res, body := chat(t, ts.URL, c.key, `{"model":"x"}`)
		if res.StatusCode != c.status {
			t.Errorf("key %q: %d %s", c.key, res.StatusCode, body)
		}
		if r := readStats(t, ts.URL, i+1).Requests[0]; r.Client != c.client {
			t.Errorf("key %q: client %q, want %q", c.key, r.Client, c.client)
		}
	}
	// Client keys also list the models.
	if code, _ := get(t, ts.URL+"/v1/models", "one-secret"); code != 200 {
		t.Errorf("models with a client key: %d", code)
	}
	if _, body := get(t, ts.URL+"/stats", ""); strings.Contains(body, "secret") {
		t.Errorf("stats shows a key: %s", body)
	}
}

func TestClientNamesWithoutKeys(t *testing.T) {
	t.Setenv("TEST_PROVIDER_KEY", "k")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "x", ""))
	if res, _ := chat(t, ts.URL, "anything", `{"model":"x"}`); res.StatusCode != 200 {
		t.Fatalf("open access: %d", res.StatusCode)
	}
	if r := readStats(t, ts.URL, 1).Requests[0]; r.Client != "" {
		t.Errorf("client = %q", r.Client)
	}
}

func TestClientsInStats(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "x", clientsConfig))
	chat(t, ts.URL, "one-secret", `{"model":"x"}`)
	chat(t, ts.URL, "one-secret", `{"model":"nope"}`)
	chat(t, ts.URL, "gw-secret", `{"model":"x"}`)
	readStats(t, ts.URL, 3)

	_, body := get(t, ts.URL+"/stats", "")
	var st struct {
		Clients []struct {
			Name             string           `json:"name"`
			Requests         int64            `json:"requests"`
			Outcomes         map[string]int64 `json:"outcomes"`
			PromptTokens     int64            `json:"prompt_tokens"`
			CompletionTokens int64            `json:"completion_tokens"`
		} `json:"clients"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Clients) != 2 {
		t.Fatalf("clients = %+v", st.Clients)
	}
	def, app := st.Clients[0], st.Clients[1]
	if def.Name != "_default" || def.Requests != 1 || def.Outcomes["success"] != 1 ||
		def.PromptTokens != 1 || def.CompletionTokens != 1 {
		t.Errorf("_default = %+v", def)
	}
	if app.Name != "app1" || app.Requests != 2 || app.Outcomes["success"] != 1 ||
		app.Outcomes["rejected"] != 1 || app.PromptTokens != 1 || app.CompletionTokens != 1 {
		t.Errorf("app1 = %+v", app)
	}
}

const protectedConfig = "server: {api_key_env: TEST_GATEWAY_KEY, protect_monitoring: true, clients: {app1: TEST_CLIENT_KEY1, app2: TEST_CLIENT_KEY2}}"

func TestMonitoringProtected(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "uniquealias", protectedConfig))
	if res, _ := chat(t, ts.URL, "one-secret", `{"model":"uniquealias"}`); res.StatusCode != 200 {
		t.Fatalf("chat: %d", res.StatusCode)
	}

	for _, path := range []string{"/stats", "/metrics"} {
		for _, key := range []string{"", "wrong-secret", "one-secret", "two-secret"} {
			code, body := get(t, ts.URL+path, key)
			if code != 401 || !strings.Contains(body, "invalid_api_key") || strings.Contains(body, "uniquealias") {
				t.Errorf("%s with key %q: %d %s", path, key, code, body)
			}
		}
		if code, body := get(t, ts.URL+path, "gw-secret"); code != 200 || !strings.Contains(body, "uniquealias") {
			t.Errorf("%s with the gateway key: %d %s", path, code, body)
		}
	}
	for _, path := range []string{"/", "/healthz", "/readyz"} {
		code, body := get(t, ts.URL+path, "")
		if code != 200 || strings.Contains(body, "uniquealias") || strings.Contains(body, "app1") {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	// Monitoring requests are not chat requests: the ring holds only the chat.
	if r := readStatsWith(t, ts.URL, "gw-secret", 1).Requests[0]; r.Client != "app1" {
		t.Errorf("request = %+v", r)
	}
}

func TestMonitoringOpenByDefault(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "uniquealias", clientsConfig))
	for _, path := range []string{"/stats", "/metrics", "/", "/healthz", "/readyz"} {
		for _, key := range []string{"", "wrong-secret", "one-secret", "gw-secret"} {
			if code, _ := get(t, ts.URL+path, key); code != 200 {
				t.Errorf("%s with key %q: %d", path, key, code)
			}
		}
	}
}

// wantReady asks /readyz without a key and compares status and body exactly.
func wantReady(t *testing.T, base string, code int, body string) {
	t.Helper()
	if got, b := get(t, base+"/readyz", ""); got != code || b != body+"\n" {
		t.Errorf("/readyz = %d %s, want %d %s", got, b, code, body)
	}
}

func TestReadyz(t *testing.T) {
	const ready = `{"status":"ready"}`

	t.Run("every key set", func(t *testing.T) {
		t.Setenv("TEST_PROVIDER_KEY", "k")
		t.Setenv("TEST_GATEWAY_KEY", "gw-secret")
		// A keyless provider has its key by definition.
		_, ts, _ := setup(t, `
server: {api_key_env: TEST_GATEWAY_KEY}
providers:
  p: {base_url: http://up.test, api_key_env: TEST_PROVIDER_KEY}
  local: {base_url: http://local.test}
aliases:
  fast: {targets: [{provider: p, model: real}]}
  home: {targets: [{provider: local, model: real}]}
`)
		wantReady(t, ts.URL, 200, ready)
	})

	t.Run("key missing", func(t *testing.T) {
		t.Setenv("TEST_PROVIDER_KEY", "k")
		// Blank counts as unset, as it does for the proxy.
		t.Setenv("TEST_OTHER_KEY", "  ")
		_, ts, _ := setup(t, `
providers:
  secretprovider: {base_url: http://up.test, api_key_env: TEST_OTHER_KEY}
  p: {base_url: http://up.test, api_key_env: TEST_PROVIDER_KEY}
aliases:
  slow: {targets: [{provider: secretprovider, model: secretmodel}]}
  fast: {targets: [{provider: secretprovider, model: secretmodel}]}
  ok: {targets: [{provider: p, model: real}]}
`)
		// The exact body holds no provider, model or variable name.
		wantReady(t, ts.URL, 503, `{"status":"not_ready","aliases":["fast","slow"]}`)
		// The variables are read at every call.
		t.Setenv("TEST_OTHER_KEY", "k")
		wantReady(t, ts.URL, 200, ready)
	})

	t.Run("one usable target of two", func(t *testing.T) {
		t.Setenv("TEST_PROVIDER_KEY", "k")
		t.Setenv("TEST_OTHER_KEY", "")
		_, ts, _ := setup(t, `
providers:
  nokey: {base_url: http://up.test, api_key_env: TEST_OTHER_KEY}
  p: {base_url: http://up.test, api_key_env: TEST_PROVIDER_KEY}
aliases:
  fast: {failover: true, targets: [{provider: nokey, model: a}, {provider: p, model: b}]}
`)
		wantReady(t, ts.URL, 200, ready)
	})

	// priority without failover only ever uses the first target.
	t.Run("pinned alias", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(up.Close)
		t.Setenv("TEST_PROVIDER_KEY", "k")
		t.Setenv("TEST_OTHER_KEY", "")
		_, ts, _ := setup(t, fmt.Sprintf(`
providers:
  nokey: {base_url: %[1]s, api_key_env: TEST_OTHER_KEY}
  p: {base_url: %[1]s, api_key_env: TEST_PROVIDER_KEY}
aliases:
  keyless: {targets: [{provider: nokey, model: a}, {provider: p, model: b}]}
  cooling: {targets: [{provider: p, model: cooled}, {provider: p, model: b}]}
  usable: {targets: [{provider: p, model: c}, {provider: nokey, model: a}]}
`, up.URL))
		chat(t, ts.URL, "", `{"model":"cooling"}`)
		wantReady(t, ts.URL, 503, `{"status":"not_ready","aliases":["cooling","keyless"]}`)
	})

	t.Run("cooldown", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(up.Close)
		t.Setenv("TEST_PROVIDER_KEY", "k")
		_, ts, _ := setup(t, yamlFor(up.URL, "fast", "cooldown: {error: 100ms}"))
		chat(t, ts.URL, "", `{"model":"fast"}`)
		wantReady(t, ts.URL, 503, `{"status":"not_ready","aliases":["fast"]}`)
		// Real time: the router's clock is out of reach from here.
		time.Sleep(150 * time.Millisecond)
		wantReady(t, ts.URL, 200, ready)
	})
}

// An empty bearer never matches, even if a key variable becomes empty after
// the checks made at load time.
func TestEmptyBearerRejected(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor(okUpstream(t).URL, "x", protectedConfig))
	t.Setenv("TEST_GATEWAY_KEY", "")
	t.Setenv("TEST_CLIENT_KEY1", "")
	for _, path := range []string{"/v1/models", "/stats", "/metrics"} {
		req, _ := http.NewRequest("GET", ts.URL+path, nil)
		req.Header.Set("Authorization", "Bearer ")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s with an empty bearer: %d", path, res.StatusCode)
		}
	}
	if res, _ := chat(t, ts.URL, "", `{"model":"x"}`); res.StatusCode != 401 {
		t.Errorf("chat without key: %d", res.StatusCode)
	}
}

// The digests stay on the stack. Converting a key longer than 32 bytes to
// bytes still allocates, as it did before the digests.
func TestClientForDoesNotAllocate(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	s, _, _ := setup(t, yamlFor("http://up.test", "x", clientsConfig))
	cfg := s.Config()
	key := strings.Repeat("k", 32)
	if n := testing.AllocsPerRun(100, func() { s.clientFor(key, cfg) }); n != 0 {
		t.Errorf("clientFor allocates %v times", n)
	}
}

// A refused monitoring request does not wait for a body still on its way.
func TestMonitoringRefusalDoesNotWaitForBody(t *testing.T) {
	setClientKeys(t, "gw-secret", "one-secret", "two-secret")
	_, ts, _ := setup(t, yamlFor("http://up.test", "x",
		"server: {api_key_env: TEST_GATEWAY_KEY, protect_monitoring: true, body_timeout: 1500ms}"))
	res, body, conn, d := stalledRequest(t, ts.URL, "GET /stats", "wrong")
	if res.StatusCode != 401 || !strings.Contains(body, "invalid_api_key") {
		t.Errorf("want 401: %d %s", res.StatusCode, body)
	}
	if d > 500*time.Millisecond {
		t.Errorf("401 after %v", d)
	}
	wantClosedWithin(t, conn, 3*time.Second)
}

// A reload with a forbidden header fails: the previous config stays, and keeps
// sending its own headers.
func TestForbiddenHeaderOnReload(t *testing.T) {
	var title atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title.Store(r.Header.Get("X-Title"))
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{}]}`)
	}))
	t.Cleanup(up.Close)
	t.Setenv("TEST_PROVIDER_KEY", "k")
	withHeaders := func(headers string) string {
		return strings.Replace(yamlFor(up.URL, "x", ""), "TEST_PROVIDER_KEY", "TEST_PROVIDER_KEY, headers: "+headers, 1)
	}
	s, ts, path := setup(t, withHeaders("{X-Title: gollm}"))

	writeConfig(t, path, withHeaders("{X-Title: other, host: s3cret}"))
	err := s.Reload()
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("reload: %v", err)
	}
	if res, body := chat(t, ts.URL, "", `{"model":"x","messages":[]}`); res.StatusCode != 200 {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	if got := title.Load(); got != "gollm" {
		t.Errorf("X-Title = %v", got)
	}
}

// Every error the gateway generates for a chat request ends with the request's
// ID, the same as X-Request-ID, so a user can quote one string to find it.
func TestGatewayErrorsCarryRequestID(t *testing.T) {
	held, _, _ := heldUpstream(t)
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(quota.Close)
	t.Setenv("TEST_GATEWAY_KEY", "gateway-secret")
	_, ts, _ := setup(t, fmt.Sprintf(`
server: {api_key_env: TEST_GATEWAY_KEY, max_body_bytes: 2048, max_concurrent: 1, body_timeout: 200ms}
providers:
  p: {base_url: %s}
  q: {base_url: %s}
aliases:
  fast: {targets: [{provider: p, model: real}]}
  text: {targets: [{provider: p, model: real, unsupported: [tools]}]}
  quota: {when_all_cooling: refuse, targets: [{provider: q, model: real}]}
`, held.URL, quota.URL))

	const key = "gateway-secret"
	check := func(code string, res *http.Response, body string) string {
		t.Helper()
		var e struct {
			Error struct{ Message, Code string }
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil || e.Error.Code != code {
			t.Errorf("%s: %d %s", code, res.StatusCode, body)
			return ""
		}
		id := res.Header.Get("X-Request-ID")
		if !hexID.MatchString(id) || !strings.HasSuffix(e.Error.Message, " (request "+id+")") {
			t.Errorf("%s: X-Request-ID %q, message %q", code, id, e.Error.Message)
		}
		return e.Error.Message
	}
	send := func(code, key, body string) string {
		t.Helper()
		res, out := chat(t, ts.URL, key, body)
		return check(code, res, out)
	}

	send("invalid_api_key", "wrong", `{"model":"fast"}`)
	send("bad_json", key, `{`)
	send("missing_model", key, `{}`)
	send("body_too_large", key, `{"model":"fast","x":"`+strings.Repeat("a", 4096)+`"}`)
	send("model_not_found", key, `{"model":"nope"}`)
	send("model_too_long", key, `{"model":"`+strings.Repeat("m", 300)+`"}`)
	res, body, _, _ := stalledUpload(t, ts.URL, key)
	check("body_timeout", res, body)
	send("no_compatible_target", key, `{"model":"text","tools":[{"type":"function"}]}`)
	waitAdmitted(t, ts.URL, 0)
	failed := send("all_targets_failed", key, `{"model":"quota"}`)
	if !strings.Contains(failed, "q/real: ") {
		t.Errorf("all_targets_failed lost the list of causes: %q", failed)
	}
	waitAdmitted(t, ts.URL, 0)
	send("all_targets_cooling", key, `{"model":"quota"}`)
	waitAdmitted(t, ts.URL, 0)
	startStream(t, ts.URL, key)
	send("gateway_busy", key, `{"model":"fast"}`)
}

// A reload that moves an alias to another provider applies to the next request;
// the stream in progress ends whole from the old one.
func TestProviderSwitchByReload(t *testing.T) {
	old, release, oldCalls := heldUpstream(t)
	var newCalls atomic.Int64
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"from p2"}}]}`)
	}))
	t.Cleanup(next.Close)
	config := func(provider string) string {
		return fmt.Sprintf(`
providers:
  p1: {base_url: %s}
  p2: {base_url: %s}
aliases:
  fast: {targets: [{provider: %s, model: real}]}
`, old.URL, next.URL, provider)
	}
	s, ts, path := setup(t, config("p1"))
	stream, _ := startStream(t, ts.URL, "")

	writeConfig(t, path, config("p2"))
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	if res, body := chat(t, ts.URL, "", `{"model":"fast"}`); res.StatusCode != 200 || !strings.Contains(body, "from p2") {
		t.Errorf("after reload: %d %s", res.StatusCode, body)
	}
	release <- struct{}{}
	if rest, err := io.ReadAll(stream); err != nil || string(rest) != "\ndata: two\n\n" {
		t.Errorf("stream: rest = %q %v", rest, err)
	}
	if o, n := oldCalls.Load(), newCalls.Load(); o != 1 || n != 1 {
		t.Errorf("calls: p1 %d, p2 %d, want 1 and 1", o, n)
	}
}

func TestExampleConfigsLoad(t *testing.T) {
	if _, err := config.Load("../../examples/gollmd.yaml"); err != nil {
		t.Fatal(err)
	}
}
