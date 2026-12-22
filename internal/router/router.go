// Package router turns a model name into the ordered list of targets to try.
package router

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/alessiogilardi/gollm/internal/config"
)

// maxEntries bounds the state: passthrough model names come from clients.
const maxEntries = 1000

// Key identifies what cools down: a provider and one of its models.
type Key struct{ Provider, Model string }

// KeyOf returns the key of a target.
func KeyOf(t config.Target) Key { return Key{Provider: t.Provider, Model: t.Model} }

// Cause is why a key is cooling down.
type Cause string

// The causes of a cooldown.
const (
	CauseRateLimit Cause = "rate_limit"
	CauseError     Cause = "error"
)

type cooldown struct {
	until time.Time
	cause Cause
}

// Router holds the state that must survive a config reload: cooldowns and
// round-robin positions. The configuration itself is passed to Plan.
type Router struct {
	mu    sync.Mutex
	until map[Key]cooldown
	next  map[string]uint  // round-robin position per alias
	now   func() time.Time // replaced in tests
}

// Plan is what to do with one request.
type Plan struct {
	Alias   string          // empty for a passthrough request
	Targets []config.Target // try in this order
}

// New returns an empty Router.
func New() *Router {
	return &Router{
		until: map[Key]cooldown{},
		next:  map[string]uint{},
		now:   time.Now,
	}
}

// Plan resolves an alias, or a direct "provider/model".
func (r *Router) Plan(c *config.Config, model string) (Plan, error) {
	if a, ok := c.Aliases[model]; ok {
		return Plan{Alias: model, Targets: r.order(model, a)}, nil
	}
	provider, real, found := strings.Cut(model, "/")
	if found && real != "" {
		if _, ok := c.Providers[provider]; ok {
			return Plan{Targets: []config.Target{{Provider: provider, Model: real}}}, nil
		}
	}
	return Plan{}, fmt.Errorf("unknown model %q: use an alias or provider/model", model)
}

// order applies strategy, failover and cooldowns.
//
//	              failover: false          failover: true
//	priority      always the first one     available ones, in list order
//	round-robin   next available one       available ones, starting from the next
func (r *Router) order(alias string, a config.Alias) []config.Target {
	// The user picks the provider by hand here: never switch behind their back.
	if a.Strategy == config.Priority && !a.Failover {
		return a.Targets[:1]
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	start := 0
	if a.Strategy == config.RoundRobin {
		start = int(r.next[alias] % uint(len(a.Targets)))
		r.next[alias]++
	}

	now := r.now()
	all := make([]config.Target, 0, len(a.Targets))
	available := make([]config.Target, 0, len(a.Targets))
	for i := range a.Targets {
		t := a.Targets[(start+i)%len(a.Targets)]
		all = append(all, t)
		if !r.until[KeyOf(t)].until.After(now) {
			available = append(available, t)
		}
	}
	// If everything is cooling down, trying anyway beats refusing the request.
	if len(available) == 0 {
		available = all
	}
	if !a.Failover {
		return available[:1]
	}
	return available
}

// Cooldown skips a target until the given time. It never shortens a cooldown:
// the cause is that of the expiry in force.
func (r *Router) Cooldown(k Key, until time.Time, cause Cause) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.until) >= maxEntries {
		now := r.now()
		for k, v := range r.until {
			if !v.until.After(now) {
				delete(r.until, k)
			}
		}
		if len(r.until) >= maxEntries {
			return
		}
	}
	if until.After(r.until[k].until) {
		r.until[k] = cooldown{until, cause}
	}
}

// Remaining says how long a target is still cooling down.
func (r *Router) Remaining(k Key) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return max(r.until[k].until.Sub(r.now()), 0)
}

// Cooldowns returns when each active cooldown ends. The map is the caller's.
func (r *Router) Cooldowns() map[Key]time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	out := map[Key]time.Time{}
	for k, v := range r.until {
		if v.until.After(now) {
			out[k] = v.until
		}
	}
	return out
}
