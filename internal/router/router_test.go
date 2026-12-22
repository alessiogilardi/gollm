package router

import (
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
	p, err := r.Plan(c, model)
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
		if _, err := r.Plan(c, bad); err == nil {
			t.Errorf("Plan(%q) should fail", bad)
		}
	}
}

func TestCooldownKeyIgnoresTargetMetadata(t *testing.T) {
	r := New()
	a := config.Target{Provider: "a", Model: "m1"}
	b := config.Target{Provider: "a", Model: "m1"}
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
