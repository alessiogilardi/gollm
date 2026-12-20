// Command memtest measures the memory of gollmd, idle and with many concurrent
// streams against a fake upstream. It works on macOS and Linux:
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
	"syscall"
	"time"
)

func main() {
	bin := flag.String("bin", "dist/gollmd", "gollmd binary to measure")
	streams := flag.Int("streams", 50, "concurrent streams")
	chunks := flag.Int("chunks", 200, "chunks per stream, one every 20ms")
	size := flag.Int("prompt", 4<<10, "prompt size in bytes")
	flag.Parse()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for range *chunks {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", strings.Repeat("x", 100))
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
	yaml := fmt.Sprintf("providers:\n  fake: {base_url: %s}\n", upstream.URL)
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		log.Fatal(err)
	}

	cmd := exec.Command(*bin, "--config", cfg, "--listen", "127.0.0.1:0")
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

	body := fmt.Sprintf(`{"model":"fake/m","stream":true,"messages":[{"role":"user","content":%q}]}`,
		strings.Repeat("p", *size))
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
			if err != nil || !strings.HasSuffix(string(out), "[DONE]\n\n") {
				log.Printf("incomplete stream: %d %v", res.StatusCode, err)
			}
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
