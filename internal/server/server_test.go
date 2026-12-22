package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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
	var st statsView
	for deadline := time.Now().Add(2 * time.Second); ; {
		_, body := get(t, base+"/stats", "")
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
	_, ts, _ := setup(t, yamlFor(up.URL, "fast", ""))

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
