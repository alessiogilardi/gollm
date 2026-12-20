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
				r.Cooldown(a, time.Now().Add(time.Hour))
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
	r.Cooldown(config.Target{Provider: "a", Model: "m1"}, time.Now().Add(time.Hour))
	r.Cooldown(config.Target{Provider: "b", Model: "m2"}, time.Now().Add(time.Hour))
	if got := plan(t, r, testConfig(t, "priority", true), "x"); got != "a/m1 b/m2" {
		t.Errorf("got %q", got)
	}
}

func TestCooldownExpiresAndNeverShrinks(t *testing.T) {
	r := New()
	now := time.Unix(1000, 0)
	r.now = func() time.Time { return now }
	a := config.Target{Provider: "a", Model: "m1"}
	r.Cooldown(a, now.Add(time.Minute))
	r.Cooldown(a, now.Add(time.Second)) // must not shorten it
	if got := r.Remaining(a); got != time.Minute {
		t.Errorf("remaining = %v", got)
	}
	now = now.Add(2 * time.Minute)
	if got := r.Remaining(a); got != 0 {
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
