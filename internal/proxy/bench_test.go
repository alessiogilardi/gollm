package proxy

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alessiogilardi/gollm/internal/config"
	"github.com/alessiogilardi/gollm/internal/metrics"
	"github.com/alessiogilardi/gollm/internal/router"
)

// Prompt sizes of the request benchmarks, the same used by tools/memtest.
var benchPrompts = []struct {
	name string
	size int
}{
	{"4KiB", 4 << 10},
	{"200KiB", 200 << 10},
}

func benchBody(promptSize int) []byte {
	return []byte(`{"model":"fast","stream":true,"temperature":0.7,"messages":[` +
		`{"role":"system","content":"You are a helpful assistant."},` +
		`{"role":"user","content":"` + strings.Repeat("a", promptSize) + `"}]}`)
}

func BenchmarkParseRequest(b *testing.B) {
	for _, p := range benchPrompts {
		b.Run(p.name, func(b *testing.B) {
			body := benchBody(p.size)
			reader := bytes.NewReader(body)
			// The request and the recorder are reused, to measure the parsing only.
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			w := httptest.NewRecorder()
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				reader.Reset(body)
				r.Body = io.NopCloser(reader)
				if _, ok := parseRequest(w, r, 1<<20, 30*time.Second); !ok {
					b.Fatal(w.Body.String())
				}
			}
		})
	}
}

func BenchmarkBuildBody(b *testing.B) {
	for _, p := range benchPrompts {
		b.Run(p.name, func(b *testing.B) {
			body := benchBody(p.size)
			r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
			w := httptest.NewRecorder()
			req, ok := parseRequest(w, r, 1<<20, 30*time.Second)
			if !ok {
				b.Fatal(w.Body.String())
			}
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := buildBody(req, "upstream-model", true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkChat measures a whole request: parsing, the attempts and the relay,
// against local upstreams that answer JSON. In the 2attempts case the first
// target answers 503, so the body is sent twice. Cooldowns are off, so every
// iteration makes the same attempts.
func BenchmarkChat(b *testing.B) {
	answer := func(code int) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			io.WriteString(w, okBody)
		}))
		b.Cleanup(s.Close)
		return s
	}
	ok, busy := answer(http.StatusOK), answer(http.StatusServiceUnavailable)
	// Each failed attempt logs a warning: keep it out of the output.
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.DiscardHandler))
	cases := []struct {
		name    string
		targets []*httptest.Server
	}{
		{"1attempt", []*httptest.Server{ok}},
		{"2attempts", []*httptest.Server{busy, ok}},
	}
	for _, p := range benchPrompts {
		for _, c := range cases {
			b.Run(p.name+"-"+c.name, func(b *testing.B) {
				var providers, targets strings.Builder
				for i, s := range c.targets {
					providers.WriteString("  p" + string(rune('0'+i)) + ": {base_url: " + s.URL + "/v1}\n")
					targets.WriteString("      - {provider: p" + string(rune('0'+i)) + ", model: real}\n")
				}
				cfg, err := config.Parse([]byte("cooldown: {error: 0s, rate_limit: 0s}\nproviders:\n" +
					providers.String() + "aliases:\n  fast:\n    failover: true\n    targets:\n" + targets.String()))
				if err != nil {
					b.Fatal(err)
				}
				px := New(router.New(), metrics.New())
				body := benchBody(p.size)
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				for b.Loop() {
					r := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
					w := httptest.NewRecorder()
					px.Chat(w, r, cfg)
					if w.Code != http.StatusOK {
						b.Fatalf("%d %s", w.Code, w.Body.String())
					}
				}
			})
		}
	}
}

// BenchmarkTailUsage follows one streamed response: the tail is filled chunk by
// chunk, enough to be trimmed, and "usage" is then read from its end.
func BenchmarkTailUsage(b *testing.B) {
	delta := []byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"m",` +
		`"choices":[{"index":0,"delta":{"content":"` + strings.Repeat("word ", 10) + `"},"finish_reason":null}]}` + "\n\n")
	final := []byte(`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"m","choices":[],` +
		`"usage":{"prompt_tokens":1000,"completion_tokens":200}}` + "\n\ndata: [DONE]\n\n")

	b.ReportAllocs()
	for b.Loop() {
		var tail tailBuffer
		for range 200 {
			tail.add(delta)
		}
		tail.add(final)
		if u := tail.usage(); u.Prompt != 1000 || u.Completion != 200 {
			b.Fatalf("usage = %d, %d", u.Prompt, u.Completion)
		}
	}
}
