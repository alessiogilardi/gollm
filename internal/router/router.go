// Package router turns a model name into the ordered list of targets to try.
package router

import (
	"errors"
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
	next  map[turn]uint    // round-robin positions
	now   func() time.Time // replaced in tests
}

// turn identifies a round-robin rotation: one per alias and per set of
// needs, so that requests with different needs, which rotate over different
// targets, do not skew each other's turns. Aliases come from the
// configuration and Needs has four values: the map stays bounded.
type turn struct {
	alias string
	needs Needs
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
		next:  map[turn]uint{},
		now:   time.Now,
	}
}

// CoolingError refuses a request for an alias with when_all_cooling: refuse
// while no target it may use is available.
type CoolingError struct {
	RetryAfter  time.Duration // until the first target is available again
	RateLimited bool          // every target is cooling for a 429
}

func (e *CoolingError) Error() string { return "all targets are cooling down" }

// ErrNoCompatibleTarget refuses a request that every target the alias may use
// declares it cannot serve.
var ErrNoCompatibleTarget = errors.New("no target supports this request")

// Needs is what a request uses among the capabilities a target can declare
// unsupported.
type Needs struct{ Images, Tools bool }

// fits says whether t does not declare unsupported anything the request needs.
func (n Needs) fits(t config.Target) bool {
	return (!n.Images || !t.Lacks(config.Images)) && (!n.Tools || !t.Lacks(config.Tools))
}

// Plan resolves an alias, or a direct "provider/model" if the configuration
// allows it. With a *CoolingError or ErrNoCompatibleTarget the Plan carries
// the alias and no target. needs only applies to aliases: a direct name
// declares nothing.
func (r *Router) Plan(c *config.Config, model string, needs Needs) (Plan, error) {
	if a, ok := c.Aliases[model]; ok {
		targets, err := r.order(model, a, needs)
		return Plan{Alias: model, Targets: targets}, err
	}
	provider, real, found := strings.Cut(model, "/")
	// With passthrough disabled the name is unknown like any other.
	if found && real != "" && c.Server.PassthroughEnabled() {
		if _, ok := c.Providers[provider]; ok {
			return Plan{Targets: []config.Target{{Provider: provider, Model: real}}}, nil
		}
	}
	if !c.Server.PassthroughEnabled() {
		return Plan{}, fmt.Errorf("unknown model %q: use an alias", model)
	}
	return Plan{}, fmt.Errorf("unknown model %q: use an alias or provider/model", model)
}

// order applies capabilities, strategy, failover and cooldowns.
//
//	              failover: false          failover: true
//	priority      always the first one     available ones, in list order
//	round-robin   next available one       available ones, starting from the next
//
// Targets that cannot serve the request are left out first; with none left,
// ErrNoCompatibleTarget. With no target available, when_all_cooling decides:
// try them anyway, or return a *CoolingError.
func (r *Router) order(alias string, a config.Alias, needs Needs) ([]config.Target, error) {
	// The user picks the provider by hand here: never switch behind their back.
	pinned := a.Strategy == config.Priority && !a.Failover
	refuse := a.WhenAllCooling == config.Refuse
	if pinned && !needs.fits(a.Targets[0]) {
		return nil, ErrNoCompatibleTarget
	}
	if pinned && !refuse {
		return a.Targets[:1], nil
	}
	targets := a.Targets
	if pinned {
		targets = targets[:1]
	}
	// Filtered before the rotation, so that the compatible targets take
	// turns evenly.
	if needs != (Needs{}) {
		compatible := make([]config.Target, 0, len(targets))
		for _, t := range targets {
			if needs.fits(t) {
				compatible = append(compatible, t)
			}
		}
		if len(compatible) == 0 {
			return nil, ErrNoCompatibleTarget
		}
		targets = compatible
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	start := 0
	if a.Strategy == config.RoundRobin {
		k := turn{alias, needs}
		start = int(r.next[k] % uint(len(targets)))
		r.next[k]++
	}

	now := r.now()
	all := make([]config.Target, 0, len(targets))
	available := make([]config.Target, 0, len(targets))
	for i := range targets {
		t := targets[(start+i)%len(targets)]
		all = append(all, t)
		if !r.until[KeyOf(t)].until.After(now) {
			available = append(available, t)
		}
	}
	if len(available) == 0 {
		if refuse {
			return nil, r.coolingError(all, now)
		}
		// Trying anyway beats refusing the request.
		available = all
	}
	if !a.Failover {
		return available[:1], nil
	}
	return available, nil
}

// coolingError describes targets that are all cooling at now. r.mu is held.
func (r *Router) coolingError(targets []config.Target, now time.Time) *CoolingError {
	e := &CoolingError{RateLimited: true}
	for _, t := range targets {
		c := r.until[KeyOf(t)]
		if left := c.until.Sub(now); e.RetryAfter == 0 || left < e.RetryAfter {
			e.RetryAfter = left
		}
		e.RateLimited = e.RateLimited && c.cause == CauseRateLimit
	}
	return e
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
