package router

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alessiogilardi/gollm/internal/config"
)

func testConfig(t *testing.T, strategy string, failover bool) *config.Config {
	t.Helper()
	y := `
providers:
  a: {base_url: http://a.test}
  b: {base_url: http://b.test}
aliases:
  x:
    strategy: ` + strategy + `
    failover: ` + map[bool]string{true: "true", false: "false"}[failover] + `
    targets:
      - {provider: a, model: m1}
      - {provider: b, model: m2}
`
	c, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func plan(t *testing.T, r *Router, c *config.Config, model string) string {
	t.Helper()
	p, err := r.Plan(c, model, Needs{})
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, tg := range p.Targets {
		s = append(s, tg.Provider+"/"+tg.Model)
	}
	return strings.Join(s, " ")
}

func TestPlan(t *testing.T) {
	a := config.Target{Provider: "a", Model: "m1"}
	cases := []struct {
		name     string
		strategy string
		failover bool
		cooled   bool     // is a/m1 cooling down?
		want     []string // successive plans
	}{
		{"priority", "priority", false, false, []string{"a/m1", "a/m1"}},
		{"priority ignores cooldown without failover", "priority", false, true, []string{"a/m1"}},
		{"priority failover", "priority", true, false, []string{"a/m1 b/m2", "a/m1 b/m2"}},
		{"priority failover skips cooled", "priority", true, true, []string{"b/m2"}},
		{"round robin", "round-robin", false, false, []string{"a/m1", "b/m2", "a/m1"}},
		{"round robin skips cooled", "round-robin", false, true, []string{"b/m2", "b/m2"}},
		{"round robin failover", "round-robin", true, false, []string{"a/m1 b/m2", "b/m2 a/m1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := New()
			if tc.cooled {
				r.Cooldown(KeyOf(a), time.Now().Add(time.Hour), CauseError)
			}
			c := testConfig(t, tc.strategy, tc.failover)
			var got []string
			for range tc.want {
				got = append(got, plan(t, r, c, "x"))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAllCooledAreRetried(t *testing.T) {
	r := New()
	r.Cooldown(KeyOf(config.Target{Provider: "a", Model: "m1"}), time.Now().Add(time.Hour), CauseError)
	r.Cooldown(KeyOf(config.Target{Provider: "b", Model: "m2"}), time.Now().Add(time.Hour), CauseError)
	if got := plan(t, r, testConfig(t, "priority", true), "x"); got != "a/m1 b/m2" {
		t.Errorf("got %q", got)
	}
}

func TestCooldownExpiresAndNeverShrinks(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	a := config.Target{Provider: "a", Model: "m1"}
	r.Cooldown(KeyOf(a), now.Add(time.Minute), CauseError)
	r.Cooldown(KeyOf(a), now.Add(time.Second), CauseError) // must not shorten it
	if got := r.Remaining(KeyOf(a)); got != time.Minute {
		t.Errorf("remaining = %v", got)
	}
	now = now.Add(2 * time.Minute)
	if got := r.Remaining(KeyOf(a)); got != 0 {
		t.Errorf("remaining = %v", got)
	}
}

func TestPassthroughAndUnknown(t *testing.T) {
	r := New()
	c := testConfig(t, "priority", false)
	// Only the first '/' separates: model names may contain slashes.
	if got := plan(t, r, c, "a/meta/llama"); got != "a/meta/llama" {
		t.Errorf("got %q", got)
	}
	for _, bad := range []string{"nope", "zz/m", "a/", ""} {
		if _, err := r.Plan(c, bad, Needs{}); err == nil {
			t.Errorf("Plan(%q) should fail", bad)
		}
	}
}

func TestCooldownKeyIgnoresTargetMetadata(t *testing.T) {
	r := New()
	a := config.Target{Provider: "a", Model: "m1"}
	b := config.Target{Provider: "a", Model: "m1", Unsupported: []string{config.Images}}
	if got := KeyOf(a); got != (Key{Provider: "a", Model: "m1"}) {
		t.Errorf("KeyOf = %+v", got)
	}
	r.Cooldown(KeyOf(a), time.Now().Add(time.Hour), CauseError)
	if r.Remaining(KeyOf(b)) == 0 {
		t.Error("the same provider and model does not share the cooldown")
	}
}

func TestCooldownsCopy(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	k, gone := Key{"a", "m1"}, Key{"b", "m2"}
	r.Cooldown(k, now.Add(time.Hour), CauseError)
	r.Cooldown(gone, now.Add(time.Second), CauseError)
	now = now.Add(time.Minute)

	got := r.Cooldowns()
	if len(got) != 1 || !got[k].Equal(time.Unix(1000, 0).Add(time.Hour)) {
		t.Fatalf("cooldowns = %v, want only the one still in the future", got)
	}
	got[gone] = now.Add(time.Hour)
	delete(got, k)
	if r.Remaining(k) == 0 || r.Remaining(gone) != 0 {
		t.Error("changing the returned map changed the router")
	}
}

func TestCooldownCauseFollowsExpiry(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	k := Key{"a", "m1"}
	r.Cooldown(k, now.Add(time.Minute), CauseRateLimit)
	r.Cooldown(k, now.Add(time.Second), CauseError) // shorter: changes nothing
	if got := r.until[k]; got.cause != CauseRateLimit || !got.until.Equal(now.Add(time.Minute)) {
		t.Errorf("after a shorter cooldown: %+v", got)
	}
	r.Cooldown(k, now.Add(time.Hour), CauseError)
	if got := r.until[k]; got.cause != CauseError || !got.until.Equal(now.Add(time.Hour)) {
		t.Errorf("after a longer cooldown: %+v", got)
	}
}

// refusing returns alias "x" of testConfig with when_all_cooling: refuse, and
// a router whose clock is stopped at now.
func refusing(t *testing.T, strategy string, failover bool) (*Router, *config.Config, time.Time) {
	t.Helper()
	c := testConfig(t, strategy, failover)
	a := c.Aliases["x"]
	a.WhenAllCooling = config.Refuse
	c.Aliases["x"] = a
	r, now := New(), time.Now()
	r.now = func() time.Time { return now }
	return r, c, now
}

func cooling(t *testing.T, r *Router, c *config.Config) CoolingError {
	t.Helper()
	p, err := r.Plan(c, "x", Needs{})
	var e *CoolingError
	if !errors.As(err, &e) {
		t.Fatalf("plan = %+v, err = %v, want a CoolingError", p, err)
	}
	if p.Alias != "x" || len(p.Targets) != 0 {
		t.Errorf("plan = %+v, want the alias and no target", p)
	}
	return *e
}

var (
	first  = Key{Provider: "a", Model: "m1"}
	second = Key{Provider: "b", Model: "m2"}
)

func TestRefuseAllRateLimited(t *testing.T) {
	for _, strategy := range []string{"priority", "round-robin"} {
		for _, failover := range []bool{false, true} {
			if strategy == "priority" && !failover {
				continue // pinned: see TestPinnedRefuse
			}
			r, c, now := refusing(t, strategy, failover)
			r.Cooldown(first, now.Add(30*time.Second), CauseRateLimit)
			r.Cooldown(second, now.Add(10*time.Second), CauseRateLimit)
			want := CoolingError{RetryAfter: 10 * time.Second, RateLimited: true}
			if got := cooling(t, r, c); got != want {
				t.Errorf("%s failover=%v: %+v, want %+v", strategy, failover, got, want)
			}
		}
	}
}

func TestRefuseMixed(t *testing.T) {
	r, c, now := refusing(t, "priority", true)
	r.Cooldown(first, now.Add(10*time.Second), CauseRateLimit)
	r.Cooldown(second, now.Add(30*time.Second), CauseError)
	want := CoolingError{RetryAfter: 10 * time.Second}
	if got := cooling(t, r, c); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
}

func TestRefuseRoundRobinPicksAvailable(t *testing.T) {
	r, c, now := refusing(t, "round-robin", false)
	r.Cooldown(first, now.Add(time.Hour), CauseRateLimit)
	for range 2 {
		if got := plan(t, r, c, "x"); got != "b/m2" {
			t.Fatalf("plan = %q", got)
		}
	}
	// The index advances on every request, refused ones included.
	r.Cooldown(second, now.Add(time.Hour), CauseRateLimit)
	cooling(t, r, c)
	r.now = func() time.Time { return now.Add(2 * time.Hour) }
	if got := plan(t, r, c, "x"); got != "b/m2" {
		t.Errorf("fourth plan = %q, want b/m2", got)
	}
}

func TestPinnedRefuse(t *testing.T) {
	r, c, now := refusing(t, "priority", false)
	// The second target does not count: neither its expiry nor its cause.
	r.Cooldown(second, now.Add(time.Second), CauseRateLimit)
	if got := plan(t, r, c, "x"); got != "a/m1" {
		t.Fatalf("plan = %q", got)
	}
	r.Cooldown(first, now.Add(20*time.Second), CauseError)
	want := CoolingError{RetryAfter: 20 * time.Second}
	if got := cooling(t, r, c); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	// Also with the second target free.
	r.now = func() time.Time { return now.Add(2 * time.Second) }
	want.RetryAfter = 18 * time.Second
	if got := cooling(t, r, c); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
}

func TestPinnedRetry(t *testing.T) {
	c := testConfig(t, "priority", false)
	r := New()
	r.Cooldown(first, time.Now().Add(time.Hour), CauseRateLimit)
	if got := plan(t, r, c, "x"); got != "a/m1" {
		t.Errorf("plan = %q, want the first target", got)
	}
}

// declaring returns testConfig with the first target of alias "x" lacking images.
func declaring(t *testing.T, strategy string, failover bool) *config.Config {
	t.Helper()
	c := testConfig(t, strategy, failover)
	a := c.Aliases["x"]
	a.Targets = slices.Clone(a.Targets)
	a.Targets[0].Unsupported = []string{config.Images}
	c.Aliases["x"] = a
	return c
}

func planWith(t *testing.T, r *Router, c *config.Config, needs Needs) string {
	t.Helper()
	p, err := r.Plan(c, "x", needs)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, tg := range p.Targets {
		s = append(s, tg.Provider+"/"+tg.Model)
	}
	return strings.Join(s, " ")
}

func TestIncompatibleTargetSkipped(t *testing.T) {
	r := New()
	c := declaring(t, "priority", true)
	if got := planWith(t, r, c, Needs{Images: true}); got != "b/m2" {
		t.Errorf("plan = %q, want only b/m2", got)
	}
	// A need the target does not lack keeps it.
	if got := planWith(t, r, c, Needs{Tools: true}); got != "a/m1 b/m2" {
		t.Errorf("plan = %q", got)
	}
}

func TestIncompatibleRoundRobin(t *testing.T) {
	r := New()
	c := declaring(t, "round-robin", false)
	for range 3 {
		if got := planWith(t, r, c, Needs{Images: true}); got != "b/m2" {
			t.Fatalf("plan = %q, want b/m2", got)
		}
	}
}

func TestIncompatibleRoundRobinTakesTurns(t *testing.T) {
	c, err := config.Parse([]byte(`
providers:
  a: {base_url: http://a.test}
  b: {base_url: http://b.test}
  c: {base_url: http://c.test}
aliases:
  x:
    strategy: round-robin
    targets:
      - {provider: a, model: m1, unsupported: [images]}
      - {provider: b, model: m2}
      - {provider: c, model: m3}
`))
	if err != nil {
		t.Fatal(err)
	}
	r := New()
	var got []string
	for range 4 {
		got = append(got, planWith(t, r, c, Needs{Images: true}))
	}
	if want := []string{"b/m2", "c/m3", "b/m2", "c/m3"}; !slices.Equal(got, want) {
		t.Errorf("plans = %v, want %v", got, want)
	}
}

func TestMixedNeedsDoNotSkewTurns(t *testing.T) {
	r := New()
	c := testConfig(t, "round-robin", false)
	a := c.Aliases["x"]
	a.Targets = slices.Clone(a.Targets)
	a.Targets[1].Unsupported = []string{config.Tools}
	c.Aliases["x"] = a
	// Plain requests alternate even with tool requests in between.
	var plain []string
	for range 4 {
		plain = append(plain, planWith(t, r, c, Needs{}))
		if got := planWith(t, r, c, Needs{Tools: true}); got != "a/m1" {
			t.Fatalf("tool plan = %q", got)
		}
	}
	if want := []string{"a/m1", "b/m2", "a/m1", "b/m2"}; !slices.Equal(plain, want) {
		t.Errorf("plain plans = %v, want %v", plain, want)
	}
}

func TestPinnedIncompatible(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		r := New()
		c := declaring(t, "priority", false)
		if refuse {
			a := c.Aliases["x"]
			a.WhenAllCooling = config.Refuse
			c.Aliases["x"] = a
		}
		p, err := r.Plan(c, "x", Needs{Images: true})
		if !errors.Is(err, ErrNoCompatibleTarget) || len(p.Targets) != 0 || p.Alias != "x" {
			t.Errorf("refuse=%v: plan = %+v, err = %v, want ErrNoCompatibleTarget", refuse, p, err)
		}
	}
}

func TestNoCompatibleTargetBeforeCooldown(t *testing.T) {
	r, c, now := refusing(t, "priority", true)
	for i := range c.Aliases["x"].Targets {
		c.Aliases["x"].Targets[i].Unsupported = []string{config.Tools}
	}
	r.Cooldown(first, now.Add(time.Hour), CauseRateLimit)
	r.Cooldown(second, now.Add(time.Hour), CauseRateLimit)
	if _, err := r.Plan(c, "x", Needs{Tools: true}); !errors.Is(err, ErrNoCompatibleTarget) {
		t.Errorf("err = %v, want ErrNoCompatibleTarget", err)
	}
}

func TestRefuseConsidersOnlyCompatible(t *testing.T) {
	r, c, now := refusing(t, "priority", true)
	a := c.Aliases["x"]
	a.Targets = slices.Clone(a.Targets)
	a.Targets[0].Unsupported = []string{config.Images}
	c.Aliases["x"] = a
	// The incompatible target is free, yet only the compatible one counts.
	r.Cooldown(second, now.Add(5*time.Second), CauseError)
	p, err := r.Plan(c, "x", Needs{Images: true})
	var e *CoolingError
	if !errors.As(err, &e) || e.RetryAfter != 5*time.Second || e.RateLimited {
		t.Errorf("plan = %+v, err = %v, want a CoolingError on b/m2 only", p, err)
	}
}

func TestPassthroughDisabledInRouter(t *testing.T) {
	r := New()
	c := testConfig(t, "priority", false)
	off := false
	c.Server.Passthrough = &off
	if _, err := r.Plan(c, "a/real", Needs{}); err == nil {
		t.Error("passthrough disabled still plans a/real")
	}
	if got := plan(t, r, c, "x"); got != "a/m1" {
		t.Errorf("aliases must still work: %q", got)
	}
}
