// Command memtest measures the memory of gollmd, idle and with many concurrent
// requests against a fake upstream, streaming (-mode sse) or not (-mode json).
// A 503 gateway_busy (server.max_concurrent, set through -extra-yaml) counts as
// rejected, not as a failure. It exits 1 unless every other response is
// complete. It works on macOS and Linux:
//
//	go run ./tools/memtest -bin dist/gollmd
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

func main() {
	if !run() {
		os.Exit(1)
	}
}

// run reports whether every accepted response was complete. It returns, rather than
// exiting, so that its deferred calls stop gollmd first.
func run() bool {
	bin := flag.String("bin", "dist/gollmd", "gollmd binary to measure")
	streams := flag.Int("streams", 50, "concurrent streams")
	chunks := flag.Int("chunks", 200, "chunks per stream, one every 20ms")
	size := flag.Int("prompt", 4<<10, "prompt size in bytes")
	mode := flag.String("mode", "sse", "response mode: sse or json")
	stderr := flag.Bool("stderr", false, "forward the stderr of gollmd")
	recovery := flag.Duration("recover", 0, "also measure RSS this long after the streams end, to see memory return")
	extraYAML := flag.String("extra-yaml", "", "text added to the generated configuration")
	flag.Parse()
	if *mode != "sse" && *mode != "json" {
		log.Fatalf("unknown -mode %q: use sse or json", *mode)
	}
	sse := *mode == "sse"

	var active, maxActive atomic.Int32
	content := strings.Repeat("x", 100)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maxActive.Load(); n > old && !maxActive.CompareAndSwap(old, n); old = maxActive.Load() {
		}
		io.Copy(io.Discard, r.Body)
		if !sse {
			time.Sleep(time.Duration(*chunks) * 20 * time.Millisecond)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}],`+
				`"usage":{"prompt_tokens":1,"completion_tokens":%d,"total_tokens":%d}}`,
				strings.Repeat(content, *chunks), *chunks, *chunks+1)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for range *chunks {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", content)
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	dir, err := os.MkdirTemp("", "memtest")
	if err != nil {
		log.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.yaml")
	yaml := configYAML(upstream.URL, *extraYAML)
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		log.Fatal(err)
	}

	cmd := exec.Command(*bin, "--config", cfg, "--listen", "127.0.0.1:0")
	if *stderr {
		cmd.Stderr = os.Stderr
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		log.Fatal(err)
	}
	defer func() {
		cmd.Process.Signal(syscall.SIGTERM)
		cmd.Wait()
	}()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		log.Fatal("no ready line: ", err)
	}
	var ready struct{ Address string }
	if err := json.Unmarshal([]byte(line), &ready); err != nil {
		log.Fatal(err)
	}

	time.Sleep(time.Second)
	fmt.Printf("idle:            %6.1f MB\n", rss(cmd.Process.Pid))

	body := fmt.Sprintf(`{"model":"fake/m","stream":%t,"messages":[{"role":"user","content":%q}]}`,
		sse, strings.Repeat("p", *size))
	var complete, rejected atomic.Int32
	var wg sync.WaitGroup
	for range *streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := http.Post("http://"+ready.Address+"/v1/chat/completions",
				"application/json", strings.NewReader(body))
			if err != nil {
				log.Print(err)
				return
			}
			defer res.Body.Close()
			out, err := io.ReadAll(res.Body)
			if err == nil && busy(res.StatusCode, out) {
				rejected.Add(1)
				return
			}
			ok := err == nil && res.StatusCode == http.StatusOK
			if sse {
				ok = ok && completeStream(string(out), *chunks)
			} else {
				ok = ok && completeJSON(out)
			}
			if !ok {
				what := "response"
				if sse {
					what = "stream"
				}
				log.Printf("incomplete %s: %d %v", what, res.StatusCode, err)
				return
			}
			complete.Add(1)
		}()
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	peak := 0.0
	for running := true; running; {
		select {
		case <-done:
			running = false
		case <-time.After(100 * time.Millisecond):
			peak = max(peak, rss(cmd.Process.Pid))
		}
	}
	fmt.Printf("%d streams peak: %6.1f MB\n", *streams, peak)
	time.Sleep(time.Second)
	fmt.Printf("after:           %6.1f MB\n", rss(cmd.Process.Pid))
	if *recovery > time.Second {
		time.Sleep(*recovery - time.Second)
		fmt.Printf("after %v: %6.1f MB\n", *recovery, rss(cmd.Process.Pid))
	}
	fmt.Printf("upstream max concurrency: %d\n", maxActive.Load())
	accepted := *streams - int(rejected.Load())
	fmt.Printf("accepted: %d, rejected: %d\n", accepted, rejected.Load())
	fmt.Printf("complete: %d/%d\n", complete.Load(), accepted)
	return int(complete.Load()) == accepted
}

// configYAML returns the configuration of gollmd, with extra appended.
func configYAML(upstreamURL, extra string) string {
	yaml := fmt.Sprintf("providers:\n  fake: {base_url: %s}\n", upstreamURL)
	if extra != "" {
		yaml += extra + "\n"
	}
	return yaml
}

// busy reports whether a response is the 503 gateway_busy refusal of
// server.max_concurrent.
func busy(status int, out []byte) bool {
	var e struct{ Error struct{ Code string } }
	return status == http.StatusServiceUnavailable && json.Unmarshal(out, &e) == nil &&
		e.Error.Code == "gateway_busy"
}

// completeStream reports whether out is exactly chunks events followed by the
// [DONE] event.
func completeStream(out string, chunks int) bool {
	events, found := strings.CutSuffix(out, "data: [DONE]\n\n")
	return found && countEvents(events) == chunks
}

// countEvents returns how many events make up events, or -1 if it is not
// exactly a sequence of "data: <JSON object>\n\n" events, each on one line.
func countEvents(events string) int {
	n := 0
	for events != "" {
		line, rest, ok := strings.Cut(events, "\n\n")
		payload, data := strings.CutPrefix(line, "data: ")
		if !ok || !data || !strings.HasPrefix(payload, "{") || strings.ContainsAny(payload, "\r\n") ||
			!json.Valid([]byte(payload)) {
			return -1
		}
		events, n = rest, n+1
	}
	return n
}

// completeJSON reports whether out is a JSON object with choices.
func completeJSON(out []byte) bool {
	var res struct{ Choices []json.RawMessage }
	return json.Unmarshal(out, &res) == nil && len(res.Choices) > 0
}

// rss returns the resident set size in MB (1 MB = 1024 KB), as ps reports it.
func rss(pid int) float64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		log.Fatal("ps: ", err)
	}
	kb, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		log.Fatal(err)
	}
	return float64(kb) / 1024
}
