// Command loadtest compares the latency of requests sent straight to a fake
// upstream with the same requests sent through gollmd:
//
//	go run ./tools/loadtest -bin dist/gollmd -scenario fail429
//
// Every client alternates a direct request and a gateway one, with the same
// body and one warm connection per path. -requests counts the measured pairs,
// shared among the clients; "started" and "completed" count every request sent,
// on both paths, warmup included. "rps" is the measured gateway requests per
// second of load, with the direct ones interleaved.
//
// The result is one JSON line on stdout. It exits 1 unless every response is
// complete, apart from the interruptions that -scenario interrupt causes on
// purpose. In -scenario fail429 and timeout every gateway request must also
// have tried the failing provider first.
package main

import (
	"bufio"
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// A -duration run alternates these two phases.
const (
	loadPhase = 30 * time.Second
	restPhase = 30 * time.Second
)

// interruptEvery is how often -scenario interrupt cuts a stream, on each path.
const interruptEvery = 10

type options struct {
	bin, mode, scenario, label, gatewayArgs, extraYAML string
	clients, requests, warmup, prompt, chunks          int
	chunkDelay, firstDelay, duration, pollStats        time.Duration
	stderr                                             bool
}

// sample holds the times of one response, from the moment it was sent.
type sample struct{ header, firstByte, total time.Duration }

type pair struct{ direct, gateway sample }

type quantiles struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
}

type timings struct {
	HeaderMS    quantiles `json:"header_ms"`
	FirstByteMS quantiles `json:"first_byte_ms"`
	TotalMS     quantiles `json:"total_ms"`
}

type result struct {
	Label          string       `json:"label"`
	GOOS           string       `json:"goos"`
	GOARCH         string       `json:"goarch"`
	Go             string       `json:"go"`
	GOGC           string       `json:"gogc"`
	GOMEMLIMIT     string       `json:"gomemlimit"`
	Mode           string       `json:"mode"`
	Scenario       string       `json:"scenario"`
	Clients        int          `json:"clients"`
	Started        int64        `json:"started"`
	Completed      int64        `json:"completed"`
	Interrupted    int64        `json:"interrupted"`
	RPS            float64      `json:"rps"`
	Direct         timings      `json:"direct"`
	Gateway        timings      `json:"gateway"`
	AddedFirstByte float64      `json:"added_first_byte_p95_ms"`
	AddedTotal     float64      `json:"added_total_p95_ms"`
	MaxConcurrency int32        `json:"upstream_max_concurrency"`
	CPUUserMS      float64      `json:"cpu_user_ms"`
	CPUSysMS       float64      `json:"cpu_sys_ms"`
	RSSStartMB     float64      `json:"rss_start_mb"`
	RSSEndMB       float64      `json:"rss_end_mb"`
	RSSCyclesMB    [][2]float64 `json:"rss_cycles_mb,omitempty"` // [start, end] of each rest
}

func main() {
	if !run() {
		os.Exit(1)
	}
}

// run reports whether every response was complete. It returns, rather than
// exiting, so that its deferred calls stop gollmd first.
func run() bool {
	var o options
	flag.StringVar(&o.bin, "bin", "dist/gollmd", "gollmd binary to measure")
	flag.StringVar(&o.mode, "mode", "sse", "response mode: sse or json")
	flag.IntVar(&o.clients, "clients", 10, "concurrent clients")
	flag.IntVar(&o.requests, "requests", 1000, "measured pairs of direct and gateway requests")
	flag.IntVar(&o.warmup, "warmup", 20, "pairs per client sent before measuring")
	flag.IntVar(&o.prompt, "prompt", 4<<10, "prompt size in bytes")
	flag.IntVar(&o.chunks, "chunks", 20, "chunks per response")
	flag.DurationVar(&o.chunkDelay, "chunk-delay", 5*time.Millisecond, "upstream pause after each chunk")
	flag.DurationVar(&o.firstDelay, "first-delay", 0, "upstream pause between the headers and the first chunk")
	flag.StringVar(&o.scenario, "scenario", "ok", "ok, fail429, timeout or interrupt")
	flag.StringVar(&o.label, "label", "", "description of the binary (default: the current git commit)")
	flag.DurationVar(&o.duration, "duration", 0, "if set, ignore -requests and alternate 30s of load and 30s of rest")
	flag.DurationVar(&o.pollStats, "poll-stats", 0, "if set, read /stats and /metrics at this interval")
	flag.StringVar(&o.gatewayArgs, "gateway-args", "", "extra arguments for gollmd, separated by spaces")
	flag.StringVar(&o.extraYAML, "extra-yaml", "", "text added to the generated configuration")
	flag.BoolVar(&o.stderr, "stderr", false, "forward the stderr of gollmd")
	flag.Parse()

	if err := o.validate(); err != nil {
		log.Print(err)
		return false
	}
	res, ok, err := measure(o)
	if err != nil {
		log.Print(err)
		return false
	}
	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		log.Print(err)
		return false
	}
	return ok
}

func (o options) validate() error {
	switch {
	case o.mode != "sse" && o.mode != "json":
		return fmt.Errorf("unknown -mode %q: use sse or json", o.mode)
	case !slices.Contains([]string{"ok", "fail429", "timeout", "interrupt"}, o.scenario):
		return fmt.Errorf("unknown -scenario %q: use ok, fail429, timeout or interrupt", o.scenario)
	case o.scenario == "interrupt" && (o.mode != "sse" || o.chunks < 2):
		return errors.New("-scenario interrupt needs -mode sse and at least 2 chunks")
	case o.clients < 1 || o.requests < 1 || o.chunks < 1 || o.warmup < 0:
		return errors.New("-clients, -requests and -chunks must be positive, -warmup not negative")
	}
	return nil
}

// measure runs the whole test. ok reports whether every response was complete.
func measure(o options) (res result, ok bool, err error) {
	up := &upstream{options: o}
	server := httptest.NewServer(up)
	defer server.Close()

	gw, err := startGateway(o, server.URL)
	if err != nil {
		return res, false, err
	}
	defer gw.stop()

	time.Sleep(time.Second)
	res.RSSStartMB = gw.rss()

	model := "fake/m"
	if o.scenario == "fail429" || o.scenario == "timeout" {
		model = "test"
	}
	load := &load{
		options:    o,
		directURL:  server.URL + "/direct/chat/completions",
		gatewayURL: gw.url + "/v1/chat/completions",
		body: fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":%q}]}`,
			model, o.mode == "sse", strings.Repeat("p", o.prompt)),
	}
	clients := make([]client, o.clients)
	for i := range clients {
		clients[i] = client{newHTTPClient(), newHTTPClient()}
	}

	stopPolling := func() {}
	if o.pollStats > 0 {
		stopPolling = poll(gw.url, o.pollStats)
	}
	defer stopPolling()

	each := func(f func(client)) {
		var wg sync.WaitGroup
		for _, c := range clients {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f(c)
			}()
		}
		wg.Wait()
	}
	each(func(c client) {
		for range o.warmup {
			load.pair(c)
		}
	})

	var (
		mu    sync.Mutex
		pairs []pair
		sent  int // measured gateway requests that completed
		busy  time.Duration
	)
	// loadWhile sends measured pairs from every client as long as more says so.
	loadWhile := func(more func() bool) {
		begin := time.Now()
		each(func(c client) {
			for more() {
				p, directOK, gatewayOK := load.pair(c)
				mu.Lock()
				if gatewayOK {
					sent++
				}
				if directOK && gatewayOK {
					pairs = append(pairs, p)
				}
				mu.Unlock()
			}
		})
		busy += time.Since(begin)
	}
	if o.duration > 0 {
		// Whole cycles only, so that every rest can be compared with the others.
		for begin := time.Now(); time.Since(begin) < o.duration; {
			deadline := time.Now().Add(loadPhase)
			loadWhile(func() bool { return time.Now().Before(deadline) })
			before := gw.rss()
			time.Sleep(restPhase)
			res.RSSCyclesMB = append(res.RSSCyclesMB, [2]float64{before, gw.rss()})
		}
	} else {
		var left atomic.Int64
		left.Store(int64(o.requests))
		loadWhile(func() bool { return left.Add(-1) >= 0 })
		time.Sleep(time.Second)
	}
	res.RSSEndMB = gw.rss()

	stopPolling()
	for _, c := range clients {
		c.direct.CloseIdleConnections()
		c.gateway.CloseIdleConnections()
	}
	state := gw.stop()
	if state == nil {
		return res, false, errors.New("gollmd did not exit cleanly: no process state")
	}

	res.Label = o.label
	if res.Label == "" {
		out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
		if err != nil {
			log.Print("no label: git rev-parse: ", err)
		}
		res.Label = strings.TrimSpace(string(out))
	}
	res.GOOS, res.GOARCH, res.Go = runtime.GOOS, runtime.GOARCH, runtime.Version()
	// The measured binary may come from another toolchain than this tool.
	if info, err := buildinfo.ReadFile(o.bin); err == nil {
		res.Go = info.GoVersion
	}
	res.GOGC, res.GOMEMLIMIT = os.Getenv("GOGC"), os.Getenv("GOMEMLIMIT")
	res.Mode, res.Scenario, res.Clients = o.mode, o.scenario, o.clients
	res.Started, res.Completed = load.started.Load(), load.completed.Load()
	res.Interrupted = load.interrupted.Load()
	res.RPS = float64(sent) / busy.Seconds()
	direct, gateway := make([]sample, len(pairs)), make([]sample, len(pairs))
	for i, p := range pairs {
		direct[i], gateway[i] = p.direct, p.gateway
	}
	res.Direct, res.Gateway = summarize(direct), summarize(gateway)
	res.AddedFirstByte = addedP95(pairs, func(s sample) time.Duration { return s.firstByte })
	res.AddedTotal = addedP95(pairs, func(s sample) time.Duration { return s.total })
	res.MaxConcurrency = up.maxActive.Load()
	res.CPUUserMS, res.CPUSysMS = millis(state.UserTime()), millis(state.SystemTime())

	// Every interruption must be one that the upstream caused, and none lost.
	injected := up.injected.Load()
	if res.Interrupted != injected {
		log.Printf("interrupted responses: %d, injected by the upstream: %d", res.Interrupted, injected)
	}
	// A complete answer proves nothing about the failover if the gateway went
	// straight to the good provider.
	failover := failoverExercised(o.scenario, load.gateway.Load(), up.bad.Load())
	if !failover {
		log.Printf("requests to the failing provider: %d, gateway requests: %d", up.bad.Load(), load.gateway.Load())
	}
	return res, res.Completed+res.Interrupted == res.Started && res.Interrupted == injected && failover, nil
}

// failoverExercised reports whether every gateway request, warmup included,
// tried the failing provider first, exactly once. The failover scenarios have
// no cooldown, so none may skip it; the other scenarios have no such provider.
func failoverExercised(scenario string, gateway, bad int64) bool {
	if scenario == "fail429" || scenario == "timeout" {
		return bad == gateway
	}
	return bad == 0
}

// upstream is the fake provider. The path says who is calling: /direct is the
// client, /good and /bad are the two providers that gollmd knows.
type upstream struct {
	options
	active, maxActive atomic.Int32
	direct, good      atomic.Int64 // streams answered, per path
	bad               atomic.Int64 // requests to /bad/, answered or not
	injected          atomic.Int64 // streams cut on purpose
}

func (u *upstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := u.active.Add(1)
	defer u.active.Add(-1)
	for old := u.maxActive.Load(); n > old && !u.maxActive.CompareAndSwap(old, n); old = u.maxActive.Load() {
	}
	io.Copy(io.Discard, r.Body)

	answered := &u.good
	switch {
	case strings.HasPrefix(r.URL.Path, "/bad/"):
		u.bad.Add(1)
		if u.scenario == "timeout" {
			<-r.Context().Done() // no headers until the gateway gives up
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
		return
	case strings.HasPrefix(r.URL.Path, "/direct/"):
		answered = &u.direct
	}
	cut := u.scenario == "interrupt" && answered.Add(1)%interruptEvery == 0

	sse := u.mode == "sse"
	if sse {
		w.Header().Set("Content-Type", "text/event-stream")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	flusher := w.(http.Flusher)
	flusher.Flush()
	time.Sleep(u.firstDelay)
	content := strings.Repeat("x", 100)
	if !sse {
		time.Sleep(time.Duration(u.chunks) * u.chunkDelay)
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}],`+
			`"usage":{"prompt_tokens":1,"completion_tokens":%d,"total_tokens":%d}}`,
			strings.Repeat(content, u.chunks), u.chunks, u.chunks+1)
		return
	}
	for i := range u.chunks {
		if cut && i == u.chunks/2 {
			u.injected.Add(1)
			panic(http.ErrAbortHandler)
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", content)
		flusher.Flush()
		time.Sleep(u.chunkDelay)
	}
	io.WriteString(w, "data: [DONE]\n\n")
}

// gateway is the running gollmd.
type gateway struct {
	url  string
	cmd  *exec.Cmd
	dir  string
	once sync.Once
}

// startGateway runs gollmd and waits for its "ready" line. On error nothing is
// left running.
func startGateway(o options, upstreamURL string) (*gateway, error) {
	dir, err := os.MkdirTemp("", "loadtest")
	if err != nil {
		return nil, err
	}
	g := &gateway{dir: dir}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(configYAML(o, upstreamURL)), 0o600); err != nil {
		g.stop()
		return nil, err
	}
	args := append([]string{"--config", path, "--listen", "127.0.0.1:0"}, strings.Fields(o.gatewayArgs)...)
	cmd := exec.Command(o.bin, args...)
	if o.stderr {
		cmd.Stderr = os.Stderr
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		g.stop()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		g.stop()
		return nil, err
	}
	g.cmd = cmd

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		g.stop()
		return nil, fmt.Errorf("no ready line (try -stderr): %w", err)
	}
	var ready struct{ Address string }
	if err := json.Unmarshal([]byte(line), &ready); err != nil {
		g.stop()
		return nil, fmt.Errorf("ready line: %w", err)
	}
	g.url = "http://" + ready.Address
	return g, nil
}

// stop terminates gollmd and returns its final state. Only the first call does
// anything.
func (g *gateway) stop() (state *os.ProcessState) {
	g.once.Do(func() {
		if g.cmd != nil {
			g.cmd.Process.Signal(syscall.SIGTERM)
			if err := g.cmd.Wait(); err != nil {
				log.Print("gollmd: ", err)
			}
			state = g.cmd.ProcessState
		}
		os.RemoveAll(g.dir)
	})
	return state
}

// rss returns the resident set size of gollmd in MB (1 MB = 1024 KB), as ps
// reports it, or 0 if it cannot be read.
func (g *gateway) rss() float64 {
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(g.cmd.Process.Pid)).Output()
	if err != nil {
		log.Print("ps: ", err)
		return 0
	}
	kb, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		log.Print("ps: ", err)
		return 0
	}
	return float64(kb) / 1024
}

// configYAML writes only keys that older gollmd binaries know too, so that two
// revisions can be compared.
func configYAML(o options, upstreamURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "providers:\n  fake: {base_url: %s/good}\n", upstreamURL)
	if o.scenario == "fail429" || o.scenario == "timeout" {
		// No cooldown, so that every request goes through the failover.
		fmt.Fprintf(&b, "  bad: {base_url: %s/bad}\n"+
			"aliases:\n  test:\n    failover: true\n    targets:\n"+
			"      - {provider: bad, model: m}\n      - {provider: fake, model: m}\n"+
			"cooldown: {rate_limit: 0s, error: 0s}\n", upstreamURL)
	}
	if o.scenario == "timeout" {
		b.WriteString("timeouts: {header: 200ms, stream_header: 200ms}\n")
	}
	if o.extraYAML != "" {
		b.WriteString(o.extraYAML + "\n")
	}
	return b.String()
}

// poll reads /stats and /metrics at every interval until the returned function
// is called.
func poll(url string, interval time.Duration) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	hc := newHTTPClient()
	go func() {
		defer close(done)
		defer hc.CloseIdleConnections()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			for _, path := range []string{"/stats", "/metrics"} {
				res, err := hc.Get(url + path)
				if err != nil {
					log.Print(err)
					continue
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
				if res.StatusCode != http.StatusOK {
					log.Printf("%s: %s", path, res.Status)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// client holds one warm connection per path.
type client struct{ direct, gateway *http.Client }

func newHTTPClient() *http.Client {
	// The timeout only keeps a hung gateway from hanging the test.
	return &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Minute}
}

// load sends the requests and counts their outcomes.
type load struct {
	options
	directURL, gatewayURL, body     string
	started, completed, interrupted atomic.Int64
	gateway                         atomic.Int64 // requests sent to gollmd
	logged                          atomic.Int64
}

// pair sends one direct request and one through the gateway.
func (l *load) pair(c client) (p pair, directOK, gatewayOK bool) {
	p.direct, directOK = l.send(c.direct, l.directURL)
	l.gateway.Add(1)
	p.gateway, gatewayOK = l.send(c.gateway, l.gatewayURL)
	return p, directOK, gatewayOK
}

// send makes one request. The sample is valid only if the response is complete.
func (l *load) send(hc *http.Client, url string) (s sample, ok bool) {
	l.started.Add(1)
	var begin time.Time
	trace := &httptrace.ClientTrace{GotFirstResponseByte: func() { s.header = time.Since(begin) }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace),
		http.MethodPost, url, strings.NewReader(l.body))
	if err != nil {
		l.fail(url, 0, err)
		return s, false
	}
	req.Header.Set("Content-Type", "application/json")
	begin = time.Now()
	res, err := hc.Do(req)
	if err != nil {
		l.fail(url, 0, err)
		return s, false
	}
	defer res.Body.Close()

	var body bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		var n int
		n, err = res.Body.Read(buf)
		if n > 0 {
			if body.Len() == 0 {
				s.firstByte = time.Since(begin)
			}
			body.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	s.total = time.Since(begin)
	cut := !errors.Is(err, io.EOF)

	switch got := classify(l.mode, res.StatusCode, body.Bytes(), cut, l.chunks); {
	case got == complete:
		l.completed.Add(1)
		return s, true
	case got == interrupted && l.scenario == "interrupt":
		l.interrupted.Add(1)
	default:
		l.fail(url, res.StatusCode, err)
	}
	return s, false
}

// fail logs the first failures only: a broken gateway fails every request.
func (l *load) fail(url string, status int, err error) {
	if l.logged.Add(1) <= 5 {
		log.Printf("incomplete response from %s: status %d: %v", url, status, err)
	}
}

type outcome int

const (
	incomplete outcome = iota
	complete
	interrupted // cut after half of the chunks, as -scenario interrupt does
)

// classify says how a response ended. cut means that reading the body failed.
func classify(mode string, status int, body []byte, cut bool, chunks int) outcome {
	if status != http.StatusOK {
		return incomplete
	}
	if mode == "json" {
		var res struct{ Choices []json.RawMessage }
		if !cut && json.Unmarshal(body, &res) == nil && len(res.Choices) > 0 {
			return complete
		}
		return incomplete
	}
	events, done := strings.CutSuffix(string(body), "data: [DONE]\n\n")
	n := countEvents(events)
	switch {
	case !cut && done && n == chunks:
		return complete
	case cut && !done && n == chunks/2:
		return interrupted
	}
	return incomplete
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

// percentile returns the nearest rank percentile p (0 to 1) of sorted, as
// metrics.stats does.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[max(int(math.Ceil(p*float64(len(sorted))))-1, 0)]
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func summarize(samples []sample) timings {
	of := func(get func(sample) time.Duration) quantiles {
		values := make([]time.Duration, len(samples))
		for i, s := range samples {
			values[i] = get(s)
		}
		slices.Sort(values)
		return quantiles{
			P50: millis(percentile(values, 0.50)),
			P95: millis(percentile(values, 0.95)),
			P99: millis(percentile(values, 0.99)),
		}
	}
	return timings{
		HeaderMS:    of(func(s sample) time.Duration { return s.header }),
		FirstByteMS: of(func(s sample) time.Duration { return s.firstByte }),
		TotalMS:     of(func(s sample) time.Duration { return s.total }),
	}
}

// addedP95 is the 95th percentile, in milliseconds, of what the gateway adds to
// the direct request of the same pair.
func addedP95(pairs []pair, get func(sample) time.Duration) float64 {
	diffs := make([]time.Duration, len(pairs))
	for i, p := range pairs {
		diffs[i] = get(p.gateway) - get(p.direct)
	}
	slices.Sort(diffs)
	return millis(percentile(diffs, 0.95))
}
