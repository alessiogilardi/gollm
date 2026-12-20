// Package server exposes the gateway's HTTP endpoints.
package server

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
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
	proxy   *proxy.Proxy
	metrics *metrics.Registry
	started time.Time
}

// New loads the configuration file and builds the server.
func New(path string) (*Server, error) {
	reg := metrics.New()
	s := &Server{path: path, metrics: reg, proxy: proxy.New(router.New(), reg), started: time.Now()}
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
	if env := c.Server.APIKeyEnv; env != "" && os.Getenv(env) == "" {
		return fmt.Errorf("server.api_key_env: environment variable %s is not set", env)
	}
	s.cfg.Store(c)
	return nil
}

// Config returns the configuration in use.
func (s *Server) Config() *config.Config { return s.cfg.Load() }

// Handler returns the routes. Only /v1/ is protected by the gateway key.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", s.auth(s.proxy.Chat))
	mux.HandleFunc("GET /v1/models", s.auth(s.models))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /stats", s.stats)
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.metrics.WritePrometheus(w)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	return mux
}

// auth checks the gateway key, if one is configured, and passes on the
// configuration snapshot, so one request never sees two different ones.
func (s *Server) auth(next func(http.ResponseWriter, *http.Request, *config.Config)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := s.Config()
		if env := cfg.Server.APIKeyEnv; env != "" {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			// Constant time, so the key cannot be guessed by timing.
			if !ok || subtle.ConstantTimeCompare([]byte(key), []byte(os.Getenv(env))) != 1 {
				proxy.WriteError(w, http.StatusUnauthorized, "authentication_error", "invalid_api_key", "invalid gateway key")
				return
			}
		}
		next(w, r, cfg)
	}
}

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
	writeJSON(w, struct {
		UptimeSeconds int64      `json:"uptime_seconds"`
		Providers     []provider `json:"providers"`
		metrics.Snapshot
	}{int64(time.Since(s.started).Seconds()), providers, s.metrics.Snapshot()})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
