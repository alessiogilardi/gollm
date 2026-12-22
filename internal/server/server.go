// Package server exposes the gateway's HTTP endpoints.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alessiogilardi/gollm/internal/config"
	"github.com/alessiogilardi/gollm/internal/metrics"
	"github.com/alessiogilardi/gollm/internal/proxy"
	"github.com/alessiogilardi/gollm/internal/router"
)

//go:embed web/index.html
var indexHTML []byte

// Server wires configuration, routing, proxy and metrics together.
type Server struct {
	path    string
	cfg     atomic.Pointer[config.Config] // swapped on reload
	router  *router.Router                // the proxy's: the source of the cooldowns
	proxy   *proxy.Proxy
	metrics *metrics.Registry
	started time.Time
	access  atomic.Pointer[slog.Logger] // nil: no access log

	// The lock keeps the count and the gauge published from it in step.
	admitMu  sync.Mutex
	admitted int64 // chat requests past authentication and the limit
}

// New loads the configuration file and builds the server.
func New(path string) (*Server, error) {
	reg := metrics.New()
	rt := router.New()
	s := &Server{path: path, metrics: reg, router: rt, proxy: proxy.New(rt, reg), started: time.Now()}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload reads the configuration file again. On error the current one stays.
// Requests in flight keep the configuration they started with.
func (s *Server) Reload() error {
	c, err := config.Load(s.path)
	if err != nil {
		return err
	}
	if err := checkKeys(c.Server); err != nil {
		return err
	}
	s.cfg.Store(c)
	return nil
}

// checkKeys verifies that every key variable is set and that no two hold the
// same key, since a key must name one client only. Errors name the variables,
// never their values.
func checkKeys(srv config.Server) error {
	if env := srv.APIKeyEnv; env != "" && os.Getenv(env) == "" {
		return fmt.Errorf("server.api_key_env: environment variable %s is not set", env)
	}
	owner := map[string]string{} // key -> variable
	if env := srv.APIKeyEnv; env != "" {
		owner[os.Getenv(env)] = env
	}
	for _, name := range slices.Sorted(maps.Keys(srv.Clients)) {
		env := srv.Clients[name]
		key := os.Getenv(env)
		if key == "" {
			return fmt.Errorf("server.clients: client %s: environment variable %s is not set", name, env)
		}
		if other, ok := owner[key]; ok {
			return fmt.Errorf("server.clients: variables %s and %s hold the same key", other, env)
		}
		owner[key] = env
	}
	return nil
}

// Config returns the configuration in use.
func (s *Server) Config() *config.Config { return s.cfg.Load() }

// SetAccessLog makes the server write one line to l for every logical request,
// when it ends. A nil l turns it off.
func (s *Server) SetAccessLog(l *slog.Logger) { s.access.Store(l) }

// Handler returns the routes. /v1/ needs a key when one is configured;
// /stats and /metrics need the gateway key with server.protect_monitoring.
// /healthz and /readyz are always free.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.track(s.auth(s.admitting(s.proxy.Chat))))
	mux.HandleFunc("GET /v1/models", s.auth(s.models))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /stats", s.monitoring(s.stats))
	mux.HandleFunc("GET /metrics", s.monitoring(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.metrics.WritePrometheus(w)
	}))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	return mux
}

// auth checks the key, if any is configured, notes the client it names in
// the request and passes on the configuration snapshot, so one request never
// sees two different ones.
func (s *Server) auth(next func(http.ResponseWriter, *http.Request, *config.Config)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := s.Config()
		if cfg.Server.KeysRequired() {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			name, valid := s.clientFor(key, cfg)
			rec := metrics.RequestFrom(r.Context())
			if !ok || !valid {
				const code = "invalid_api_key"
				skipBody(w, r, cfg)
				if rec != nil {
					rec.Outcome, rec.Status, rec.Reason = metrics.OutcomeRejected, http.StatusUnauthorized, code
				}
				proxy.WriteError(w, http.StatusUnauthorized, "authentication_error", code, "invalid gateway key")
				return
			}
			if rec != nil {
				rec.Client = name
			}
		}
		next(w, r, cfg)
	}
}

// clientFor returns the client whose key is key: an empty name for the
// gateway key. It compares key with every configured key, in constant time
// and without stopping at a match, so that timing tells neither a key nor
// which client holds it. Reload ensures no two variables hold the same key.
func (s *Server) clientFor(key string, cfg *config.Config) (name string, ok bool) {
	presented := sha256.Sum256([]byte(key))
	found := 0
	if env := cfg.Server.APIKeyEnv; env != "" {
		found |= keyMatch(&presented, os.Getenv(env))
	}
	for client, env := range cfg.Server.Clients {
		match := keyMatch(&presented, os.Getenv(env))
		found |= match
		if match == 1 {
			name = client
		}
	}
	return name, found == 1
}

// monitoring lets a request reach next only with the gateway key, when
// server.protect_monitoring is set: a client key is refused too. These are
// not chat requests, so they are not recorded.
func (s *Server) monitoring(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg := s.Config(); cfg.Server.ProtectMonitoring {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			presented := sha256.Sum256([]byte(key))
			if keyMatch(&presented, os.Getenv(cfg.Server.APIKeyEnv)) != 1 || !ok {
				skipBody(w, r, cfg)
				proxy.WriteError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "invalid gateway key")
				return
			}
		}
		next(w, r)
	}
}

// keyMatch returns 1 if presented is the digest of configured, 0 otherwise. It
// compares digests, so the time taken tells nothing of the key's length. An
// empty configured key matches nothing: an empty presented key never passes.
func keyMatch(presented *[sha256.Size]byte, configured string) int {
	if configured == "" {
		return 0
	}
	want := sha256.Sum256([]byte(configured))
	return subtle.ConstantTimeCompare(presented[:], want[:])
}

// skipBody readies the refusal of a request whose body is not read, so that a
// client still uploading gets it at once. After the handler net/http reads
// what is left of an unread body, up to 256 KiB, before it sends the answer;
// it does not when the answer closes the connection, and then reads it only
// after sending. The read deadline bounds that read, so a client that stalls
// keeps the connection for body_timeout at most. A client that sends the whole
// body before reading the answer can still read it, since the body is read.
func skipBody(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
	if r.ContentLength == 0 {
		return
	}
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(cfg.Server.BodyTimeout))
}

// admit takes a slot, unless cfg has a limit and every slot is taken. The limit
// is the one of the request's own configuration, so a reload applies to new
// requests and never stops those already admitted.
func (s *Server) admit(cfg *config.Config) (release func(), ok bool) {
	s.admitMu.Lock()
	defer s.admitMu.Unlock()
	if limit := cfg.Server.MaxConcurrent; limit > 0 && s.admitted >= int64(limit) {
		return nil, false
	}
	s.admitted++
	s.metrics.SetAdmitted(s.admitted)
	return func() {
		s.admitMu.Lock()
		defer s.admitMu.Unlock()
		s.admitted--
		s.metrics.SetAdmitted(s.admitted)
	}, true
}

// admitting runs next only if the request is admitted, and otherwise answers at
// once, without reading the body or calling a provider.
func (s *Server) admitting(next func(http.ResponseWriter, *http.Request, *config.Config)) func(http.ResponseWriter, *http.Request, *config.Config) {
	return func(w http.ResponseWriter, r *http.Request, cfg *config.Config) {
		release, ok := s.admit(cfg)
		if !ok {
			const code = "gateway_busy"
			if rec := metrics.RequestFrom(r.Context()); rec != nil {
				rec.Outcome, rec.Status, rec.Reason = metrics.OutcomeRejected, http.StatusServiceUnavailable, code
			}
			skipBody(w, r, cfg)
			w.Header().Set("Retry-After", "1")
			proxy.WriteError(w, http.StatusServiceUnavailable, "server_error", code, "gateway is busy, retry later")
			return
		}
		defer release() // also on a panic that aborts the response
		next(w, r, cfg)
	}
}

// track records every request it wraps as a logical request, from before
// authentication, and returns its ID in X-Request-ID. The request is finished
// exactly once, even when the handler aborts with a panic.
func (s *Server) track(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := s.metrics.Begin(time.Now())
		w.Header().Set("X-Request-ID", rec.ID)
		tw := &trackingWriter{ResponseWriter: w, rec: rec}
		ctx := metrics.WithRequest(r.Context(), rec)
		defer func() {
			p := recover()
			if rec.Outcome == "" {
				switch {
				case ctx.Err() != nil:
					rec.Outcome = metrics.OutcomeCanceled
				case p != nil:
					// A handler that broke off did not succeed.
					rec.Outcome = metrics.OutcomeInterrupted
				default:
					rec.Outcome = metrics.OutcomeSuccess
				}
			}
			s.metrics.Finish(rec, time.Now())
			if l := s.access.Load(); l != nil {
				logRequest(l, rec)
			}
			if p != nil {
				panic(p)
			}
		}()
		next(tw, r.WithContext(ctx))
	}
}

// logRequest writes the access log line of a finished request. It takes only
// the fields of the record, never headers or content.
func logRequest(l *slog.Logger, rec *metrics.Request) {
	// Dereferenced: the text handler would print the pointer's address.
	var firstByte any
	if rec.FirstByteMS != nil {
		firstByte = *rec.FirstByteMS
	}
	attrs := []slog.Attr{
		slog.String("id", rec.ID),
		slog.String("alias", rec.Alias),
		slog.String("client", rec.Client),
		slog.String("outcome", string(rec.Outcome)),
		slog.Int("status", rec.Status),
		slog.Int64("duration_ms", rec.DurationMS),
		slog.Any("first_byte_ms", firstByte),
		slog.Int("attempts", len(rec.Attempts)),
	}
	for _, a := range rec.Attempts {
		attrs = append(attrs, slog.Group("attempt."+strconv.Itoa(a.Seq),
			"provider", a.Provider, "model", a.Model, "status", a.Status,
			"class", a.Class, "upstream_id", a.UpstreamID))
	}
	l.LogAttrs(context.Background(), slog.LevelInfo, "request", attrs...)
}

// trackingWriter notes when the first byte of the body is written, whoever
// writes it. Unwrap lets http.NewResponseController reach Flush and the
// deadlines of the underlying writer.
type trackingWriter struct {
	http.ResponseWriter
	rec *metrics.Request
}

func (w *trackingWriter) Write(b []byte) (int, error) {
	if w.rec.FirstByte != 0 {
		return w.ResponseWriter.Write(b)
	}
	// Timed before the write, noted only if a byte got through.
	at := max(time.Since(w.rec.Time), 1)
	n, err := w.ResponseWriter.Write(b)
	if n > 0 {
		w.rec.FirstByte = at
	}
	return n, err
}

func (w *trackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) models(w http.ResponseWriter, _ *http.Request, cfg *config.Config) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	data := []model{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Aliases)) {
		data = append(data, model{ID: name, Object: "model", OwnedBy: "gollmd"})
	}
	writeJSON(w, map[string]any{"object": "list", "data": data})
}

// readyz answers 200 if every alias has at least one target its requests can
// reach, whose key is set and that is not cooling down, and otherwise 503 with
// the names of the others. With priority and no failover only the first target
// can be reached.
// It is free for anyone, so it names no provider, model or variable. What a
// target declares unsupported does not count.
func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	cfg := s.Config()
	cooldowns := s.router.Cooldowns()
	usable := func(t config.Target) bool {
		if _, cooling := cooldowns[router.KeyOf(t)]; cooling {
			return false
		}
		// As the proxy does: no variable means no key is needed, and a blank
		// one is not set.
		env := cfg.Providers[t.Provider].APIKeyEnv
		return env == "" || strings.TrimSpace(os.Getenv(env)) != ""
	}
	var unserved []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Aliases)) {
		a := cfg.Aliases[name]
		targets := a.Targets
		if a.Strategy == config.Priority && !a.Failover {
			targets = targets[:1]
		}
		if !slices.ContainsFunc(targets, usable) {
			unserved = append(unserved, name)
		}
	}
	status, code := "ready", http.StatusOK
	if len(unserved) > 0 {
		status, code = "not_ready", http.StatusServiceUnavailable
	}
	writeJSONStatus(w, code, struct {
		Status  string   `json:"status"`
		Aliases []string `json:"aliases,omitempty"`
	}{status, unserved})
}

func (s *Server) stats(w http.ResponseWriter, _ *http.Request) {
	type provider struct {
		Name   string `json:"name"`
		KeySet bool   `json:"key_set"` // never the key itself
	}
	cfg := s.Config()
	providers := []provider{}
	for _, name := range slices.Sorted(maps.Keys(cfg.Providers)) {
		env := cfg.Providers[name].APIKeyEnv
		providers = append(providers, provider{name, env == "" || os.Getenv(env) != ""})
	}
	snapshot := s.metrics.Snapshot()
	cooldowns := s.router.Cooldowns()
	for i := range snapshot.Targets {
		t := &snapshot.Targets[i]
		// The overflow row adds up many models: no cooldown is its own.
		if t.Model == metrics.Overflow {
			continue
		}
		if until, ok := cooldowns[router.Key{Provider: t.Provider, Model: t.Model}]; ok {
			t.CooldownActive, t.ActiveCooldownUntil = true, &until
		}
	}
	writeJSON(w, struct {
		UptimeSeconds int64      `json:"uptime_seconds"`
		Providers     []provider `json:"providers"`
		metrics.Snapshot
	}{int64(time.Since(s.started).Seconds()), providers, snapshot})
}

func writeJSON(w http.ResponseWriter, v any) { writeJSONStatus(w, http.StatusOK, v) }

func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
