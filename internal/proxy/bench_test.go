package proxy

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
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
				if _, ok := parseRequest(w, r, 1<<20); !ok {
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
			req, ok := parseRequest(w, r, 1<<20)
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
		if prompt, completion := tail.usage(); prompt != 1000 || completion != 200 {
			b.Fatalf("usage = %d, %d", prompt, completion)
		}
	}
}
