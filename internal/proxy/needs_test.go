package proxy

import (
	"encoding/json"
	"testing"

	"github.com/alessiogilardi/gollm/internal/router"
)

// referenceNeeds is detectNeeds written with encoding/json maps, which match
// keys exactly and keep the last of duplicates.
func referenceNeeds(fields map[string]json.RawMessage) router.Needs {
	var needs router.Needs
	var tools []json.RawMessage
	if json.Unmarshal(fields["tools"], &tools) == nil {
		needs.Tools = len(tools) > 0
	}
	var messages []json.RawMessage
	_ = json.Unmarshal(fields["messages"], &messages)
	for _, m := range messages {
		var msg map[string]json.RawMessage
		var parts []json.RawMessage
		if json.Unmarshal(m, &msg) != nil || json.Unmarshal(msg["content"], &parts) != nil {
			continue
		}
		for _, p := range parts {
			var part map[string]json.RawMessage
			var typ string
			if json.Unmarshal(p, &part) == nil && json.Unmarshal(part["type"], &typ) == nil && typ == "image_url" {
				needs.Images = true
			}
		}
	}
	return needs
}

func FuzzDetectNeeds(f *testing.F) {
	for _, s := range []string{
		`{"tools":[{"type":"function"}]}`,
		`{"tools":[ ]}`,
		`{"messages":[{"content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`,
		`{"messages":[{"content":[{"type":"text","text":"\"image_url\""}]}]}`,
		`{"messages":[{"content":[{"type":"image_url","type":"text"}],"Content":[]}]}`,
		`{"messages":[{"cont\u0065nt":[{"typ\u0065":"image\u005furl"}]}]}`,
		`{"messages":[1,"s",null,[],{"content":[1,null,"image_url",{"type":["image_url"]}]}]}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &fields) != nil {
			return
		}
		if got, want := detectNeeds(fields), referenceNeeds(fields); got != want {
			t.Errorf("%s: %+v, want %+v", body, got, want)
		}
	})
}
