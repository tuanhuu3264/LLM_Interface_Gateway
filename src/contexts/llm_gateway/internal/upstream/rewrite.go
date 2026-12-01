package upstream

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// member is a top-level field the gateway decides: Key and Value (valid JSON).
type member struct {
	Key   string
	Value []byte
}

var errNotObject = errors.New("request body is not a JSON object")

// rewriteTopLevel returns a copy of the JSON object obj in which every
// top-level member whose key matches one in set is dropped, and the members of
// set are appended at the end, in order. All other bytes, nested values
// included, are copied as they are: one pass, no decoding of messages.
//
// Keys match case-insensitively (after unescaping), like encoding/json does
// when the HTTP layer reads the body: a client sending "Max_Tokens" next to
// "max_tokens" cannot make the backend see a value other than the one the
// gateway decided (and reserved quota for).
//
// obj comes from the HTTP layer, which has already decoded it, so it is valid
// JSON; the scanner still checks bounds and returns errNotObject instead of
// panicking on anything malformed.
func rewriteTopLevel(obj []byte, set []member) ([]byte, error) {
	i := skipSpace(obj, 0)
	if i >= len(obj) || obj[i] != '{' {
		return nil, errNotObject
	}
	i++
	out := make([]byte, 0, len(obj)+64)
	out = append(out, '{')
	first := true
	for {
		i = skipSpace(obj, i)
		if i >= len(obj) {
			return nil, errNotObject
		}
		switch obj[i] {
		case '}':
			for _, m := range set {
				if !first {
					out = append(out, ',')
				}
				first = false
				out = append(out, '"')
				out = append(out, m.Key...) // keys are fixed ASCII names
				out = append(out, '"', ':')
				out = append(out, m.Value...)
			}
			return append(out, '}'), nil
		case ',':
			i++
			continue
		case '"':
		default:
			return nil, errNotObject
		}

		keyStart := i
		keyEnd, ok := skipString(obj, i)
		if !ok {
			return nil, errNotObject
		}
		i = skipSpace(obj, keyEnd)
		if i >= len(obj) || obj[i] != ':' {
			return nil, errNotObject
		}
		valStart := skipSpace(obj, i+1)
		valEnd, ok := skipValue(obj, valStart)
		if !ok {
			return nil, errNotObject
		}
		i = valEnd

		if overridden(obj[keyStart:keyEnd], set) {
			continue
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		out = append(out, obj[keyStart:keyEnd]...)
		out = append(out, ':')
		out = append(out, obj[valStart:valEnd]...)
	}
}

// overridden reports whether the quoted key matches a member of set.
func overridden(quotedKey []byte, set []member) bool {
	key := quotedKey[1 : len(quotedKey)-1]
	if bytes.IndexByte(key, '\\') >= 0 { // rare: an escaped key, decode it
		var s string
		if json.Unmarshal(quotedKey, &s) != nil {
			return false
		}
		key = []byte(s)
	}
	for _, m := range set {
		if strings.EqualFold(string(key), m.Key) {
			return true
		}
	}
	return false
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index just after the string starting at b[i] == '"'.
func skipString(b []byte, i int) (int, bool) {
	for j := i + 1; j < len(b); j++ {
		switch b[j] {
		case '\\':
			j++
		case '"':
			return j + 1, true
		}
	}
	return 0, false
}

// skipValue returns the index just after the JSON value starting at b[i].
func skipValue(b []byte, i int) (int, bool) {
	if i >= len(b) {
		return 0, false
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for j := i; j < len(b); j++ {
			switch b[j] {
			case '"':
				end, ok := skipString(b, j)
				if !ok {
					return 0, false
				}
				j = end - 1
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1, true
				}
			}
		}
		return 0, false
	default: // number, true, false, null
		j := i
		for j < len(b) && !strings.ContainsRune(",}] \t\r\n", rune(b[j])) {
			j++
		}
		return j, j > i
	}
}
