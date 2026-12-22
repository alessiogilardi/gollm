package proxy

import (
	"bytes"
	"encoding/json"

	"github.com/alessiogilardi/gollm/internal/router"
)

// detectNeeds finds what a request uses among the capabilities a target can
// declare unsupported: tools with a non-empty tools array, images with a
// message content part of type image_url. Only the keys "content" and "type"
// are read, matched exactly and the last of duplicates counting as in
// encoding/json, so a text that mentions image_url does not count.
//
// It walks the bytes of fields, valid JSON already decoded once, without
// decoding them: however many messages and parts, nothing is copied or kept.
func detectNeeds(fields map[string]json.RawMessage) router.Needs {
	var needs router.Needs
	if t := fields["tools"]; len(t) > 0 && t[0] == '[' {
		needs.Tools = !isEmpty(t)
	}
	if m := fields["messages"]; len(m) > 0 && m[0] == '[' {
		elements(m, func(msg []byte) bool {
			needs.Images = msg[0] == '{' && hasImage(lastValue(msg, "content"))
			return needs.Images
		})
	}
	return needs
}

// hasImage says whether a message content is an array with a part of type
// image_url.
func hasImage(content []byte) bool {
	if len(content) == 0 || content[0] != '[' {
		return false
	}
	found := false
	elements(content, func(part []byte) bool {
		found = part[0] == '{' && stringIs(lastValue(part, "type"), "image_url")
		return found
	})
	return found
}

// isEmpty says whether a JSON array has no element.
func isEmpty(array []byte) bool {
	i := skipSpace(array, 1)
	return i >= len(array) || array[i] == ']'
}

// elements calls f with each element of a JSON array until f returns true.
func elements(array []byte, f func(element []byte) bool) {
	i := skipSpace(array, 1)
	for i < len(array) && array[i] != ']' {
		end := skipValue(array, i)
		if end == i || f(array[i:end]) { // end == i only on invalid JSON

			return
		}
		i = skipSpace(array, end)
		if i < len(array) && array[i] == ',' {
			i = skipSpace(array, i+1)
		}
	}
}

// lastValue returns the value of the last member named key in a JSON
// object, or nil.
func lastValue(object []byte, key string) []byte {
	var value []byte
	i := skipSpace(object, 1)
	for i < len(object) && object[i] == '"' {
		end := skipString(object, i)
		name := object[i:end]
		i = skipSpace(object, end)
		if i >= len(object) || object[i] != ':' {
			return value
		}
		i = skipSpace(object, i+1)
		vend := skipValue(object, i)
		if stringIs(name, key) {
			value = object[i:vend]
		}
		i = skipSpace(object, vend)
		if i < len(object) && object[i] == ',' {
			i = skipSpace(object, i+1)
		}
	}
	return value
}

// stringIs says whether raw is the JSON string s. Only a string with escapes,
// rare in keys and types, is decoded, and only if short.
func stringIs(raw []byte, s string) bool {
	if len(raw) < 2 || raw[0] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	escaped := false
	for _, c := range inner {
		if c == '\\' {
			escaped = true
			break
		}
	}
	if !escaped {
		return string(inner) == s
	}
	if len(raw) > 64 {
		return false
	}
	var decoded string
	return json.Unmarshal(raw, &decoded) == nil && decoded == s
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index after the string that starts at b[i].
func skipString(b []byte, i int) int {
	for i++; i < len(b); {
		q := bytes.IndexByte(b[i:], '"')
		if q < 0 {
			return len(b)
		}
		i += q
		// The quote ends the string unless an odd run of backslashes
		// escapes it.
		n := 0
		for j := i - 1; b[j] == '\\'; j-- {
			n++
		}
		i++
		if n%2 == 0 {
			return i
		}
	}
	return len(b)
}

// skipValue returns the index after the value that starts at b[i].
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return len(b)
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				i = skipString(b, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return len(b)
	}
	// A number, true, false or null.
	for i < len(b) && b[i] != ',' && b[i] != '}' && b[i] != ']' &&
		b[i] != ' ' && b[i] != '\t' && b[i] != '\n' && b[i] != '\r' {
		i++
	}
	return i
}
