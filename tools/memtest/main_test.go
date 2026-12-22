package main

import "testing"

func TestCompleteStream(t *testing.T) {
	event := "data: {\"choices\":[]}\n\n"
	done := "data: [DONE]\n\n"
	for in, want := range map[string]bool{
		event + event + done:                      true,
		event + done:                              false,
		event + event:                             false,
		"data: {\n\n" + event + done:              false,
		"data: {\n}\n\n" + event + done:           false,
		": x\n\n" + event + event + done:          false,
		event + "data: {\"choices\":[]}\n" + done: false,
		event + done + event + done:               false,
		event + event + done + "x":                false,
	} {
		if got := completeStream(in, 2); got != want {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestBusy(t *testing.T) {
	refusal := `{"error":{"message":"busy","type":"server_error","code":"gateway_busy"}}`
	for _, c := range []struct {
		status int
		out    string
		want   bool
	}{
		{503, refusal, true},
		{502, refusal, false},
		{503, `{"error":{"code":"upstream_error"}}`, false},
		{503, "not json", false},
		{200, `{"choices":[{}]}`, false},
	} {
		if got := busy(c.status, []byte(c.out)); got != c.want {
			t.Errorf("%d %s: %v, want %v", c.status, c.out, got, c.want)
		}
	}
}

func TestConfigYAML(t *testing.T) {
	base := "providers:\n  fake: {base_url: http://u}\n"
	if got := configYAML("http://u", ""); got != base {
		t.Errorf("no extra: %q", got)
	}
	extra := "server: {max_concurrent: 10}"
	if got := configYAML("http://u", extra); got != base+extra+"\n" {
		t.Errorf("with extra: %q", got)
	}
}
