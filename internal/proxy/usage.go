package proxy

import (
	"bytes"
	"encoding/json"
)

const tailSize = 16 << 10

// tailBuffer keeps the last bytes of a response. The "usage" object is at the
// end, both in a JSON answer and in the last chunks of a stream, so there is
// no need to parse (or keep in memory) the whole content.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) add(p []byte) {
	t.b = append(t.b, p...)
	// Trim only now and then, to avoid moving memory at every chunk.
	if len(t.b) > 2*tailSize {
		t.b = t.b[:copy(t.b, t.b[len(t.b)-tailSize:])]
	}
}

// usage returns the token counts of the last non-null "usage" object, or zeros.
// Quotes inside the generated text are escaped in JSON, so the pattern cannot
// match the content.
func (t *tailBuffer) usage() (prompt, completion int64) {
	rest := t.b
	for {
		i := bytes.LastIndex(rest, []byte(`"usage"`))
		if i < 0 {
			return 0, 0
		}
		value, found := bytes.CutPrefix(bytes.TrimSpace(rest[i+len(`"usage"`):]), []byte(":"))
		if found {
			var u *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
			}
			// Decode stops at the end of the object and ignores what follows.
			if json.NewDecoder(bytes.NewReader(value)).Decode(&u) == nil && u != nil {
				return u.Prompt, u.Completion
			}
		}
		rest = rest[:i]
	}
}
