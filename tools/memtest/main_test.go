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
