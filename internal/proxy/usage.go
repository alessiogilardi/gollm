package proxy

import (
	"bytes"
	"encoding/json"
)

const tailSize = 16 << 10

// tailBuffer keeps the last bytes of a response. The "usage" object is at the
// end, both in a JSON answer and in the last chunks of a stream, so there is
// no need to parse (or keep in memory) the whole content.
type tailBuffer struct {
	b           []byte
	trimmed     bool // the start of the response was dropped
	atLineStart bool // what is kept starts at the beginning of a line
}

func (t *tailBuffer) add(p []byte) {
	t.b = append(t.b, p...)
	// Trim only now and then, to avoid moving memory at every chunk.
	if len(t.b) > 2*tailSize {
		prev := t.b[len(t.b)-tailSize-1]
		t.trimmed, t.atLineStart = true, prev == '\n' || prev == '\r'
		t.b = t.b[:copy(t.b, t.b[len(t.b)-tailSize:])]
	}
}

// usageResult holds the token counts of a response. A count is zero also when it
// is unknown: the Known fields tell the two cases apart.
type usageResult struct {
	Prompt, Completion           int64
	PromptKnown, CompletionKnown bool
	Found                        bool // there is a "usage" object, even an empty one
}

// state is "reported" with both counts, "partial" with a "usage" object that
// lacks one or both, and "missing" without an object.
func (u usageResult) state() string {
	switch {
	case u.PromptKnown && u.CompletionKnown:
		return "reported"
	case u.Found:
		return "partial"
	}
	return "missing"
}

// usage returns the content of the last non-null "usage" object. Quotes inside
// the generated text are escaped in JSON, so the pattern cannot match the
// content.
func (t *tailBuffer) usage() (result usageResult) {
	rest := t.b
	for {
		i := bytes.LastIndex(rest, []byte(`"usage"`))
		if i < 0 {
			return result
		}
		value, found := bytes.CutPrefix(bytes.TrimSpace(rest[i+len(`"usage"`):]), []byte(":"))
		if found {
			var u *struct {
				Prompt     *int64 `json:"prompt_tokens"`
				Completion *int64 `json:"completion_tokens"`
			}
			// Decode stops at the end of the object and ignores what follows.
			if json.NewDecoder(bytes.NewReader(value)).Decode(&u) == nil && u != nil {
				result.Found = true
				if u.Prompt != nil {
					result.Prompt, result.PromptKnown = *u.Prompt, true
				}
				if u.Completion != nil {
					result.Completion, result.CompletionKnown = *u.Completion, true
				}
				return result
			}
		}
		rest = rest[:i]
	}
}

// streamError reports whether the provider sent an error inside the response:
// an object with a top-level "error" object. With sse the kept "data:" lines are
// examined, so an error followed by much more data is not seen. Otherwise the
// whole body is needed: complete says that nothing of it was dropped.
func (t *tailBuffer) streamError(sse, complete bool) bool {
	if !sse {
		return complete && hasError(t.b)
	}
	rest := t.b
	if !t.trimmed {
		rest = bytes.TrimPrefix(rest, bom) // allowed at the start of the stream
	} else if !t.atLineStart {
		_, rest = cutLine(rest) // drop the partial line
	}
	for len(rest) > 0 {
		var line []byte
		line, rest = cutLine(rest)
		if data, found := bytes.CutPrefix(line, []byte("data:")); found && hasError(data) {
			return true
		}
	}
	return false
}

// cutLine splits b after its first line, which in SSE ends at CR, LF or CRLF.
// A CRLF leaves an empty line behind, which is harmless here.
func cutLine(b []byte) (line, rest []byte) {
	i := bytes.IndexAny(b, "\r\n")
	if i < 0 {
		return b, nil
	}
	return b[:i], b[i+1:]
}

func hasError(object []byte) bool {
	// Most lines do not mention an error: do not decode them.
	if !bytes.Contains(object, []byte(`"error"`)) {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(object, &fields) != nil {
		return false
	}
	return bytes.HasPrefix(fields["error"], []byte("{"))
}
