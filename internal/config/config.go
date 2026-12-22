// Package config loads and validates the gateway YAML configuration.
package config

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// Routing strategies of an alias.
const (
	Priority   = "priority"
	RoundRobin = "round-robin"
)

// What an alias does when every target it may use is cooling down.
const (
	Retry  = "retry"  // try anyway
	Refuse = "refuse" // answer at once
)

// Capabilities a target may declare it lacks.
const (
	Images = "images" // image parts in the messages
	Tools  = "tools"  // a non-empty tools array
)

// Config is the whole configuration file.
//
// A Config is never modified after Parse returns it: a reload builds a new one
// and swaps the pointer, so requests in flight keep the one they started with.
type Config struct {
	Server    Server              `yaml:"server"`
	Timeouts  Timeouts            `yaml:"timeouts"`
	Cooldown  Cooldown            `yaml:"cooldown"`
	Providers map[string]Provider `yaml:"providers"`
	Aliases   map[string]Alias    `yaml:"aliases"`
}

// Server holds the settings of the gateway's own endpoint.
type Server struct {
	// APIKeyEnv names the variable holding the gateway key. Empty: no auth.
	APIKeyEnv    string `yaml:"api_key_env"`
	MaxBodyBytes int64  `yaml:"max_body_bytes"`
	// MaxConcurrent caps the chat requests admitted at once. 0: no limit.
	MaxConcurrent int `yaml:"max_concurrent"`
	// BodyTimeout bounds the time to receive a request body, from when the
	// request is admitted.
	BodyTimeout time.Duration `yaml:"body_timeout"`
	// Passthrough allows direct "provider/model" names. nil: allowed.
	Passthrough *bool `yaml:"passthrough"`
	// Clients maps a client name to the variable holding that client's key.
	// Its requests carry the name. The gateway key, if any, stays valid.
	Clients map[string]string `yaml:"clients"`
	// ProtectMonitoring makes /stats and /metrics accept only the gateway key.
	ProtectMonitoring bool `yaml:"protect_monitoring"`
}

// KeysRequired says whether the API needs a key: the gateway's or a client's.
func (s Server) KeysRequired() bool { return s.APIKeyEnv != "" || len(s.Clients) > 0 }

// PassthroughEnabled says whether direct "provider/model" names are allowed.
func (s Server) PassthroughEnabled() bool { return s.Passthrough == nil || *s.Passthrough }

// Timeouts bound each phase of the wait for a provider, never the whole
// response: a total timeout would cut long streams.
type Timeouts struct {
	StreamHeader time.Duration `yaml:"stream_header"`
	Header       time.Duration `yaml:"header"`
	FirstData    time.Duration `yaml:"first_data"` // from the headers to the first data
	Idle         time.Duration `yaml:"idle"`       // silence while relaying; 0 disables
}

// TimeoutOverrides are the timeouts a provider sets for itself. A field left
// out is inherited; nil, unlike 0, means left out.
type TimeoutOverrides struct {
	StreamHeader *time.Duration `yaml:"stream_header"`
	Header       *time.Duration `yaml:"header"`
	FirstData    *time.Duration `yaml:"first_data"`
	Idle         *time.Duration `yaml:"idle"`
}

// over returns t with the fields set in o replaced.
func (t Timeouts) over(o *TimeoutOverrides) Timeouts {
	if o == nil {
		return t
	}
	set := func(dst, src *time.Duration) {
		if src != nil {
			*dst = *src
		}
	}
	set(&t.StreamHeader, o.StreamHeader)
	set(&t.Header, o.Header)
	set(&t.FirstData, o.FirstData)
	set(&t.Idle, o.Idle)
	return t
}

func (t Timeouts) validate() error {
	if t.Header <= 0 || t.StreamHeader <= 0 || t.FirstData <= 0 {
		return errors.New("every timeout must be positive")
	}
	if t.Idle < 0 {
		return errors.New("timeouts.idle cannot be negative")
	}
	return nil
}

// validateClients checks the client names and that every client has a
// variable of its own.
func (s Server) validateClients() error {
	names := slices.Sorted(maps.Keys(s.Clients))
	owner := map[string]string{} // variable -> first client using it
	for _, name := range names {
		// '_' starts the names of the reserved rows, such as _default and _other.
		if name == "" || strings.Contains(name, "/") || strings.HasPrefix(name, "_") {
			return fmt.Errorf("server.clients: client %q: name must be non-empty, without '/' and not start with '_'", name)
		}
		env := s.Clients[name]
		if env == "" {
			return fmt.Errorf("server.clients: client %q: api_key_env must name a variable", name)
		}
		if env == s.APIKeyEnv {
			return fmt.Errorf("server.clients: client %s uses server.api_key_env %s", name, env)
		}
		if other, ok := owner[env]; ok {
			return fmt.Errorf("server.clients: clients %s and %s use the same variable %s", other, name, env)
		}
		owner[env] = name
	}
	return nil
}

// Cooldown says for how long a failing target is skipped.
type Cooldown struct {
	RateLimit time.Duration `yaml:"rate_limit"` // 429 without Retry-After
	Error     time.Duration `yaml:"error"`      // network error, timeout, 5xx; 0 disables
}

// Provider is an OpenAI-compatible upstream.
type Provider struct {
	BaseURL      string `yaml:"base_url"`
	APIKeyEnv    string `yaml:"api_key_env"`
	IncludeUsage bool   `yaml:"include_usage"`
	// Headers are sent with every request to this provider. The values may
	// be secrets: they appear in no message.
	Headers Headers `yaml:"headers"`
	// Timeouts override the global ones, field by field.
	Timeouts *TimeoutOverrides `yaml:"timeouts"`
	resolved Timeouts          // set by validate
}

// Headers maps a header name to its value.
type Headers map[string]string

// UnmarshalYAML replaces the decoder's error, which quotes the start of a
// value of the wrong shape: here that may be a secret.
func (h *Headers) UnmarshalYAML(node *yaml.Node) error {
	if err := node.Decode((*map[string]string)(h)); err != nil {
		return fmt.Errorf("line %d: headers must map each header name, written once, to a string", node.Line)
	}
	return nil
}

// forbiddenHeaders belong to the gateway or to the connection.
var forbiddenHeaders = []string{
	"Authorization", "Content-Type", "Content-Length", "Host", "Connection", "Transfer-Encoding",
	"Upgrade", "Te", "Trailer", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection",
	// A compressed response would be relayed without its Content-Encoding.
	"Accept-Encoding",
	// The same key on independent requests gets an earlier completion back, or
	// later ones refused.
	"Idempotency-Key", "X-Idempotency-Key",
	// A provider echoing it would copy the value into /stats, the access log
	// and X-Upstream-Request-ID.
	"X-Request-ID",
	// Framing the gateway owns: a wrong encoding breaks every call, and
	// 100-continue delays every body.
	"Content-Encoding", "Expect",
}

// validateHeaders checks the static headers of a provider. Its errors name a
// header and never show a value.
func (p Provider) validateHeaders() error {
	seen := map[string]string{} // lower-case name -> name as written
	for _, name := range slices.Sorted(maps.Keys(p.Headers)) {
		// Cut at the first other byte: in a mistyped "name:value" what
		// follows is the value.
		if i := strings.IndexFunc(name, notTokenChar); i >= 0 || name == "" {
			return fmt.Errorf("headers: name starting %q is not a valid HTTP header name", name[:max(i, 0)])
		}
		if slices.ContainsFunc(forbiddenHeaders, func(f string) bool { return strings.EqualFold(f, name) }) {
			return fmt.Errorf("headers: %s cannot be set", name)
		}
		lower := strings.ToLower(name)
		if other, ok := seen[lower]; ok {
			return fmt.Errorf("headers: %s and %s are the same header", other, name)
		}
		seen[lower] = name
		// net/http would refuse such a value at every request.
		if strings.ContainsFunc(p.Headers[name], func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }) {
			return fmt.Errorf("headers: the value of %s contains a control character", name)
		}
	}
	return nil
}

// notTokenChar says whether r cannot be part of an HTTP token (RFC 9110).
func notTokenChar(r rune) bool {
	return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		strings.ContainsRune("!#$%&'*+-.^_`|~", r))
}

// Alias is a logical model name.
type Alias struct {
	Strategy string `yaml:"strategy"`
	Failover bool   `yaml:"failover"`
	// WhenAllCooling is Retry or Refuse: what to do when no target is
	// available because of cooldowns.
	WhenAllCooling string   `yaml:"when_all_cooling"`
	Targets        []Target `yaml:"targets"`
}

// DeclaresUnsupported says whether any target declares a capability it
// lacks: only then is a request inspected for what it needs.
func (a Alias) DeclaresUnsupported() bool {
	for _, t := range a.Targets {
		if len(t.Unsupported) > 0 {
			return true
		}
	}
	return false
}

// Target is one real model at one provider.
type Target struct {
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// Unsupported lists the capabilities (Images, Tools) the target lacks. A
	// capability left out is unknown, and assumed present.
	Unsupported []string `yaml:"unsupported"`
}

// Lacks says whether the target declares the capability unsupported.
func (t Target) Lacks(capability string) bool { return slices.Contains(t.Unsupported, capability) }

// Load reads and validates a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

// Parse decodes and validates YAML.
func Parse(data []byte) (*Config, error) {
	if strings.TrimSpace(string(data)) == "" {
		return nil, errors.New("config is empty")
	}
	// Defaults are set before decoding, so that only the keys present in the
	// file overwrite them and an explicit 0 stays distinguishable.
	c := &Config{
		Server:   Server{MaxBodyBytes: 10 << 20, BodyTimeout: 30 * time.Second},
		Timeouts: Timeouts{StreamHeader: 30 * time.Second, Header: 120 * time.Second, FirstData: 30 * time.Second},
		Cooldown: Cooldown{RateLimit: time.Minute, Error: 15 * time.Second},
	}
	// Unknown fields are errors: a typo must not be silently ignored.
	if err := yaml.Load(data, c, yaml.WithKnownFields()); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// validate checks the configuration and normalises it.
func (c *Config) validate() error {
	if c.Server.MaxBodyBytes <= 0 {
		return errors.New("server.max_body_bytes must be positive")
	}
	if c.Server.MaxConcurrent < 0 {
		return errors.New("server.max_concurrent cannot be negative")
	}
	if c.Server.BodyTimeout <= 0 {
		return errors.New("server.body_timeout must be positive")
	}
	if err := c.Server.validateClients(); err != nil {
		return err
	}
	if c.Server.ProtectMonitoring && c.Server.APIKeyEnv == "" {
		return errors.New("server.protect_monitoring needs server.api_key_env")
	}
	if err := c.Timeouts.validate(); err != nil {
		return err
	}
	if c.Cooldown.RateLimit < 0 || c.Cooldown.Error < 0 {
		return errors.New("cooldown durations cannot be negative")
	}
	for name, p := range c.Providers {
		if name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("provider %q: name must be non-empty and without '/'", name)
		}
		u, err := url.Parse(p.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			// The value is not echoed: it could contain a credential.
			return fmt.Errorf("provider %q: base_url must be a plain http(s) URL, without credentials or query", name)
		}
		if err := p.validateHeaders(); err != nil {
			return fmt.Errorf("provider %q: %w", name, err)
		}
		p.BaseURL = strings.TrimRight(p.BaseURL, "/")
		p.resolved = c.Timeouts.over(p.Timeouts)
		if err := p.resolved.validate(); err != nil {
			return fmt.Errorf("provider %q: %w", name, err)
		}
		c.Providers[name] = p
	}
	for name, a := range c.Aliases {
		// A '/' is reserved for the "provider/model" passthrough syntax.
		if name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("alias %q: name must be non-empty and without '/'", name)
		}
		if a.Strategy == "" {
			a.Strategy = Priority
		}
		if a.Strategy != Priority && a.Strategy != RoundRobin {
			return fmt.Errorf("alias %q: unknown strategy %q", name, a.Strategy)
		}
		if a.WhenAllCooling == "" {
			a.WhenAllCooling = Retry
		}
		if a.WhenAllCooling != Retry && a.WhenAllCooling != Refuse {
			return fmt.Errorf("alias %q: unknown when_all_cooling %q", name, a.WhenAllCooling)
		}
		if len(a.Targets) == 0 {
			return fmt.Errorf("alias %q: needs at least one target", name)
		}
		for _, t := range a.Targets {
			if _, ok := c.Providers[t.Provider]; !ok {
				return fmt.Errorf("alias %q: unknown provider %q", name, t.Provider)
			}
			if t.Model == "" {
				return fmt.Errorf("alias %q: target of %q has no model", name, t.Provider)
			}
			for _, u := range t.Unsupported {
				if u != Images && u != Tools {
					return fmt.Errorf("alias %q: unknown unsupported capability %q", name, u)
				}
			}
		}
		c.Aliases[name] = a
	}
	return nil
}

// TimeoutsFor returns the timeouts that apply to a provider: the global ones
// with its own on top. An unknown provider gets the global ones.
func (c *Config) TimeoutsFor(provider string) Timeouts {
	if p, ok := c.Providers[provider]; ok {
		return p.resolved
	}
	return c.Timeouts
}

// MissingKeys lists the provider key variables that are not set, sorted.
func (c *Config) MissingKeys() []string {
	var missing []string
	for _, p := range c.Providers {
		if p.APIKeyEnv != "" && os.Getenv(p.APIKeyEnv) == "" {
			missing = append(missing, p.APIKeyEnv)
		}
	}
	slices.Sort(missing)
	return slices.Compact(missing)
}
