package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	if res.StatusCode != 413 {
		t.Errorf("status = %d", res.StatusCode)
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
