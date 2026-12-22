// Command gollmd is a small LLM gateway with an OpenAI-compatible API.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alessiogilardi/gollm/internal/envfile"
	"github.com/alessiogilardi/gollm/internal/server"
)

// Exit codes: part of the contract with whoever starts the process.
const (
	exitOK      = 0
	exitRuntime = 1 // cannot listen, or the server failed
	exitConfig  = 2 // invalid flags or configuration
)

const shutdownTimeout = 30 * time.Second

// version is set at build time by the Makefile.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is main with its inputs and outputs as parameters. stdout carries only
// the "ready" line; logs go to stderr.
func run(args []string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	slog.SetDefault(log)

	flags := flag.NewFlagSet("gollmd", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", os.Getenv("GOLLM_CONFIG"), "configuration file (or GOLLM_CONFIG)")
	envFile := flags.String("env-file", "", "file with KEY=value lines, for the API keys (the real environment wins)")
	listen := flags.String("listen", "127.0.0.1:8080", "listen address; port 0 picks a free one")
	accessLog := flags.Bool("access-log", false, "log one line for every chat request")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitConfig
	}
	if *path == "" {
		log.Error("no configuration: use --config or set GOLLM_CONFIG")
		return exitConfig
	}
	// Before the configuration: keys must be there when it is checked.
	if *envFile != "" {
		if err := envfile.Load(*envFile); err != nil {
			log.Error("cannot read the env file", "error", err)
			return exitConfig
		}
	}
	srv, err := server.New(*path)
	if err != nil {
		log.Error("cannot load the configuration", "error", err)
		return exitConfig
	}
	if *accessLog {
		srv.SetAccessLog(log)
	}

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Error("cannot listen", "error", err)
		return exitRuntime
	}
	warn(log, srv, listener.Addr())

	// Signals are caught before "ready", so the parent can send them at once.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: it would cut long streams.
		ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- httpServer.Serve(listener) }()

	address := listener.Addr().(*net.TCPAddr)
	if err := json.NewEncoder(stdout).Encode(map[string]any{
		"event": "ready", "address": address.String(), "port": address.Port,
		"pid": os.Getpid(), "version": version,
	}); err != nil {
		log.Warn("cannot write the ready line", "error", err)
	}

	for {
		select {
		case err := <-served:
			log.Error("server failed", "error", err)
			return exitRuntime
		case sig := <-signals:
			if sig == syscall.SIGHUP {
				if err := srv.Reload(); err != nil {
					log.Error("reload failed, keeping the previous configuration", "error", err)
					continue
				}
				log.Info("configuration reloaded")
				warn(log, srv, listener.Addr())
				continue
			}
			log.Info("shutting down", "signal", sig.String())
			// A second signal kills the process without waiting.
			signal.Reset(syscall.SIGTERM, os.Interrupt)
			ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			if err := httpServer.Shutdown(ctx); err != nil {
				log.Warn("requests still running, closing them", "error", err)
				httpServer.Close()
			}
			return exitOK
		}
	}
}

// warn reports configurations that work but are probably not intended.
func warn(log *slog.Logger, srv *server.Server, addr net.Addr) {
	cfg := srv.Config()
	for _, name := range cfg.MissingKeys() {
		log.Warn("provider key not set", "variable", name)
	}
	if tcp, ok := addr.(*net.TCPAddr); ok && !tcp.IP.IsLoopback() && cfg.Server.APIKeyEnv == "" {
		log.Warn("listening beyond localhost without a gateway key: anyone on the network can use your quota",
			"address", addr.String())
	}
}
