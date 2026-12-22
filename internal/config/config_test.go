package config

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const minimal = `
providers:
  groq:
    base_url: https://api.groq.com/openai/v1/
    api_key_env: TEST_GROQ_KEY
aliases:
  fast:
    targets:
      - {provider: groq, model: some-model}
`

func TestParseAppliesDefaults(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeouts.StreamHeader != 30*time.Second || c.Timeouts.Header != 120*time.Second {
		t.Errorf("timeouts = %+v", c.Timeouts)
	}
	if c.Timeouts.FirstData != 30*time.Second || c.Timeouts.Idle != 0 {
		t.Errorf("timeouts = %+v", c.Timeouts)
	}
	if c.Cooldown.RateLimit != time.Minute || c.Cooldown.Error != 15*time.Second {
		t.Errorf("cooldown = %+v", c.Cooldown)
	}
	a := c.Aliases["fast"]
	if a.Strategy != Priority || a.Failover || a.WhenAllCooling != Retry {
		t.Errorf("alias defaults = %+v", a)
	}
	if got := c.Providers["groq"].BaseURL; got != "https://api.groq.com/openai/v1" {
		t.Errorf("base_url = %q, want no trailing slash", got)
	}
	if c.Server.MaxBodyBytes != 10<<20 {
		t.Errorf("max body = %d", c.Server.MaxBodyBytes)
	}
	if c.Server.MaxConcurrent != 0 {
		t.Errorf("max concurrent = %d, want no limit", c.Server.MaxConcurrent)
	}
	if c.Server.BodyTimeout != 30*time.Second {
		t.Errorf("body timeout = %v", c.Server.BodyTimeout)
	}
}

func TestParseOverridesDefaults(t *testing.T) {
	c, err := Parse([]byte(minimal + `
timeouts: {stream_header: 5s, first_data: 5s, idle: 1m}
cooldown: {error: 0s}
server: {body_timeout: 5s}
`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeouts.StreamHeader != 5*time.Second || c.Timeouts.Header != 120*time.Second {
		t.Errorf("timeouts = %+v", c.Timeouts)
	}
	if c.Timeouts.FirstData != 5*time.Second || c.Timeouts.Idle != time.Minute {
		t.Errorf("timeouts = %+v", c.Timeouts)
	}
	if c.Cooldown.Error != 0 || c.Cooldown.RateLimit != time.Minute {
		t.Errorf("cooldown = %+v", c.Cooldown)
	}
	if c.Server.BodyTimeout != 5*time.Second {
		t.Errorf("body timeout = %v", c.Server.BodyTimeout)
	}
}

// withTimeouts is minimal with the given timeouts for its provider.
func withTimeouts(mapping string) string {
	return strings.Replace(minimal, "    base_url:", "    timeouts: "+mapping+"\n    base_url:", 1)
}

func TestProviderTimeoutsInheritFieldByField(t *testing.T) {
	c, err := Parse([]byte(withTimeouts("{header: 7s, first_data: 8s}") +
		"timeouts: {stream_header: 5s, idle: 1m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := Timeouts{StreamHeader: 5 * time.Second, Header: 7 * time.Second,
		FirstData: 8 * time.Second, Idle: time.Minute}
	if got := c.TimeoutsFor("groq"); got != want {
		t.Errorf("provider = %+v, want %+v", got, want)
	}
	if got := c.TimeoutsFor("unknown"); got != c.Timeouts {
		t.Errorf("unknown provider = %+v, want the global %+v", got, c.Timeouts)
	}
}

func TestProviderWithoutTimeoutsGetsTheGlobalOnes(t *testing.T) {
	c, err := Parse([]byte(minimal + "timeouts: {header: 9s}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.TimeoutsFor("groq"); got != c.Timeouts || got.Header != 9*time.Second {
		t.Errorf("provider = %+v", got)
	}
}

func TestProviderTimeoutExplicitZero(t *testing.T) {
	c, err := Parse([]byte(withTimeouts("{idle: 0s}") + "timeouts: {idle: 1m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.TimeoutsFor("groq").Idle; got != 0 {
		t.Errorf("idle = %v, want 0", got)
	}
}

func TestParseRejectsInvalidConfig(t *testing.T) {
	cases := map[string]struct{ yaml, want string }{
		"unknown field":           {minimal + "stategy: x\n", "stategy"},
		"unknown provider":        {strings.Replace(minimal, "provider: groq", "provider: nope", 1), "nope"},
		"bad strategy":            {strings.Replace(minimal, "    targets:", "    strategy: random\n    targets:", 1), "random"},
		"bad when_all_cooling":    {strings.Replace(minimal, "    targets:", "    when_all_cooling: wait\n    targets:", 1), `unknown when_all_cooling "wait"`},
		"slash in alias":          {strings.Replace(minimal, "  fast:", "  a/b:", 1), "a/b"},
		"no targets":              {"aliases:\n  x: {targets: []}\n", "target"},
		"bad url":                 {strings.Replace(minimal, "https://api.groq.com/openai/v1/", "api.groq.com", 1), "base_url"},
		"credentials in url":      {strings.Replace(minimal, "https://api.groq.com", "https://u:p@api.groq.com", 1), "base_url"},
		"zero timeout":            {minimal + "timeouts: {stream_header: 0s}\n", "timeout"},
		"zero first data":         {minimal + "timeouts: {first_data: 0s}\n", "timeout"},
		"negative max concurrent": {minimal + "server: {max_concurrent: -1}\n", "max_concurrent cannot be negative"},
		"zero body timeout":       {minimal + "server: {body_timeout: 0s}\n", "body_timeout must be positive"},
		"negative body timeout":   {minimal + "server: {body_timeout: -1s}\n", "body_timeout must be positive"},
		"negative idle":           {minimal + "timeouts: {idle: -1s}\n", "idle"},
		"provider zero header":    {withTimeouts("{header: 0s}"), `provider "groq": every timeout must be positive`},
		"provider zero stream":    {withTimeouts("{stream_header: 0s}"), "every timeout must be positive"},
		"provider zero data":      {withTimeouts("{first_data: 0s}"), "every timeout must be positive"},
		"provider negative idle":  {withTimeouts("{idle: -1s}"), `provider "groq": timeouts.idle cannot be negative`},
		"provider unknown field":  {withTimeouts("{headr: 1s}"), "headr"},
		"empty file":              {"", "empty"},
		"bad unsupported":         {strings.Replace(minimal, "model: some-model}", "model: some-model, unsupported: [audio]}", 1), `unknown unsupported capability "audio"`},
		"empty client name":       {minimal + "server: {clients: {'': K1}}\n", "name must be non-empty"},
		"slash in client name":    {minimal + "server: {clients: {a/b: K1}}\n", `client "a/b"`},
		"reserved client name":    {minimal + "server: {clients: {_default: K1}}\n", `client "_default"`},
		"client without variable": {minimal + "server: {clients: {a: ''}}\n", `client "a": api_key_env`},
		"clients share variable":  {minimal + "server: {clients: {a: K, b: K}}\n", "clients a and b use the same variable K"},
		"client uses gateway var": {minimal + "server: {api_key_env: K, clients: {a: K}}\n", "client a uses server.api_key_env K"},
		"protect without key":     {minimal + "server: {protect_monitoring: true, clients: {a: K1}}\n", "server.protect_monitoring needs server.api_key_env"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want mention of %q", err, tc.want)
			}
		})
	}
}

func TestLoadReadsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(minimal), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestMissingKeys(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_GROQ_KEY", "")
	if got := c.MissingKeys(); len(got) != 1 || got[0] != "TEST_GROQ_KEY" {
		t.Errorf("missing = %v", got)
	}
	t.Setenv("TEST_GROQ_KEY", "x")
	if got := c.MissingKeys(); len(got) != 0 {
		t.Errorf("missing = %v", got)
	}
}

func TestParseAcceptsWhenAllCoolingRefuse(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(minimal, "    targets:", "    when_all_cooling: refuse\n    targets:", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Aliases["fast"].WhenAllCooling; got != Refuse {
		t.Errorf("when_all_cooling = %q", got)
	}
}

func TestPassthroughDefaultsToEnabled(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Server.PassthroughEnabled() {
		t.Error("passthrough should be enabled by default")
	}
	c, err = Parse([]byte(minimal + "server: {passthrough: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.PassthroughEnabled() {
		t.Error("passthrough: false is ignored")
	}
}

func TestUnsupportedCapabilities(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if c.Aliases["fast"].DeclaresUnsupported() {
		t.Error("an alias without unsupported declares it")
	}
	c, err = Parse([]byte(strings.Replace(minimal, "model: some-model}", "model: some-model, unsupported: [images, tools]}", 1)))
	if err != nil {
		t.Fatal(err)
	}
	a := c.Aliases["fast"]
	if !a.DeclaresUnsupported() {
		t.Error("an alias with unsupported does not declare it")
	}
	if got := a.Targets[0]; !got.Lacks(Images) || !got.Lacks(Tools) {
		t.Errorf("target = %+v", got)
	}
}

func TestParseClients(t *testing.T) {
	c, err := Parse([]byte(minimal + "server: {api_key_env: GW, clients: {app1: K1, app2: K2}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Server.Clients; len(got) != 2 || got["app1"] != "K1" || got["app2"] != "K2" {
		t.Errorf("clients = %v", got)
	}
	if c.Server.KeysRequired() != true {
		t.Error("clients require a key")
	}
	c, err = Parse([]byte(minimal + "server: {clients: {app1: K1}}\n"))
	if err != nil || !c.Server.KeysRequired() {
		t.Errorf("clients without api_key_env: %v %v", c, err)
	}
	c, err = Parse([]byte(minimal))
	if err != nil || c.Server.KeysRequired() {
		t.Errorf("no keys: %v %v", c, err)
	}
}

func TestParseProtectMonitoring(t *testing.T) {
	c, err := Parse([]byte(minimal))
	if err != nil || c.Server.ProtectMonitoring {
		t.Errorf("default: %v %v", c, err)
	}
	c, err = Parse([]byte(minimal + "server: {api_key_env: GW, protect_monitoring: true}\n"))
	if err != nil || !c.Server.ProtectMonitoring {
		t.Errorf("enabled: %v %v", c, err)
	}
}

func withHeaders(headers string) []byte {
	return []byte(strings.Replace(minimal, "api_key_env: TEST_GROQ_KEY", "api_key_env: TEST_GROQ_KEY\n    headers: "+headers, 1))
}

func TestParseProviderHeaders(t *testing.T) {
	c, err := Parse(withHeaders("{X-Title: gollm, \"x_!#$%&'*+.^`|~-9\": \"a\\tb è\", X-Empty: \"\"}"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Providers["groq"].Headers["X-Title"]; got != "gollm" {
		t.Errorf("X-Title = %q", got)
	}
}

// The error names the header and never shows its value.
func TestParseRejectsHeaders(t *testing.T) {
	rejected := func(t *testing.T, headers, name string) {
		t.Helper()
		_, err := Parse(withHeaders(headers))
		if err == nil {
			t.Fatalf("%s was accepted", headers)
		}
		if !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: error %q", headers, err)
		}
	}
	for _, name := range []string{
		"Authorization", "Content-Type", "Content-Length", "Host", "Connection", "Transfer-Encoding",
		"Upgrade", "Te", "Trailer", "Keep-Alive", "Proxy-Authorization", "Proxy-Connection", "Accept-Encoding",
		"Idempotency-Key", "X-Idempotency-Key", "X-Request-ID", "Content-Encoding", "Expect",
	} {
		for _, n := range []string{name, strings.ToLower(name), strings.ToUpper(name)} {
			rejected(t, "{"+n+": s3cret}", n)
		}
	}
	for _, name := range []string{"", "X Title", "X:Title", "X/Title", "Título", "X\nY"} {
		quoted := strconv.Quote(name)
		rejected(t, "{"+quoted+": s3cret}", "header")
	}
	for _, value := range []string{`"s3cret\r\nX-Other: 1"`, `"s3cret\n"`, `"s3cret\0"`, `"s3cret\x7f"`} {
		rejected(t, "{X-Title: "+value+"}", "X-Title")
	}
	// Shapes the YAML decoder itself refuses, quoting the start of the value.
	for _, headers := range []string{"s3cret", "X-Key:s3cret", "[s3cret]", "{X-Title: [s3cret]}", "{X-Title: {a: s3cret}}"} {
		_, err := Parse(withHeaders(headers))
		if err == nil || !strings.Contains(err.Error(), "headers") || strings.Contains(err.Error(), "s3c") ||
			strings.Contains(err.Error(), "X-Key:") {
			t.Errorf("%s: error %v", headers, err)
		}
	}
	// The same header twice: which value wins would be random.
	rejected(t, "{X-Title: s3cret, x-title: s3cret}", "-")
}
