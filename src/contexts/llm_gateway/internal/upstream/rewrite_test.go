package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

var testSet = []member{
	{"model", []byte(`"internal"`)},
	{"stream", []byte(`true`)},
	{"max_tokens", []byte(`256`)},
	{"stream_options", []byte(`{"include_usage":true}`)},
}

// reference is the old way: decode to a map, override, encode. Keys are
// compared case-insensitively here too, to match rewriteTopLevel.
func reference(t *testing.T, obj []byte, set []member) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(obj, &m); err != nil {
		t.Fatalf("reference decode: %v", err)
	}
	for k := range m {
		for _, s := range set {
			if strings.EqualFold(k, s.Key) {
				delete(m, k)
			}
		}
	}
	for _, s := range set {
		var v any
		_ = json.Unmarshal(s.Value, &v)
		m[s.Key] = v
	}
	return m
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("output is not valid JSON: %v\n%s", err, b)
	}
	return m
}

var rewriteCases = map[string]string{
	"plain":             `{"model":"public","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`,
	"empty":             `{}`,
	"spaces":            " {\n \"model\" : \"public\" , \"top_p\" : 1 \n} ",
	"nested braces":     `{"messages":[{"role":"user","content":"a } ] { [ , : \" b"}],"tools":[{"f":{"x":[1,{"y":2}]}}]}`,
	"escapes in string": `{"messages":[{"content":"\\\"\\\\ \u00e9 \ud83c\udf38"}],"user":"a\"b"}`,
	"duplicate keys":    `{"model":"a","model":"b","stream":false,"max_tokens":9,"max_tokens":10}`,
	"case variants":     `{"Model":"x","MAX_TOKENS":999999,"Stream":false,"Stream_Options":{"include_usage":false}}`,
	"escaped key":       `{"mod\u0065l":"sneaky","t":1}`,
	"literals":          `{"a":true,"b":false,"c":null,"d":-1.5e3,"e":0}`,
	"existing options":  `{"stream_options":{"include_usage":false,"other":1},"n":2}`,
}

// TestRewriteMatchesReference: same JSON value as decode/override/encode, the
// gateway's values win over any client copy (duplicates, case variants,
// escaped keys), and everything else survives untouched.
func TestRewriteMatchesReference(t *testing.T) {
	for name, in := range rewriteCases {
		out, err := rewriteTopLevel([]byte(in), testSet)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, want := decode(t, out), reference(t, []byte(in), testSet); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got  %v\n want %v\n out  %s", name, got, want, out)
		}
		if n := strings.Count(string(out), `"model":`); n != 1 {
			t.Errorf("%s: %d model keys in output, want exactly 1: %s", name, n, out)
		}
	}
}

// Untouched members are copied byte for byte (no re-encoding of messages).
func TestRewriteCopiesBytes(t *testing.T) {
	msgs := `[{"role":"user","content":"Xin chào 🌸 \u00e9"}]`
	out, err := rewriteTopLevel([]byte(`{"messages": `+msgs+`}`), testSet)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"messages":`+msgs) {
		t.Errorf("messages bytes changed: %s", out)
	}
}

func TestRewriteRejectsMalformed(t *testing.T) {
	for _, in := range []string{``, `[]`, `"x"`, `{"a":1`, `{"a"}`, `{"a":"unterminated}`, `{"a":[1,2}`, `{1:2}`} {
		if _, err := rewriteTopLevel([]byte(in), testSet); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}

// FuzzRewrite: for any valid JSON object, the output decodes to the same value
// as the reference. Run longer with: go test -fuzz FuzzRewrite ./...upstream/
func FuzzRewrite(f *testing.F) {
	for _, in := range rewriteCases {
		f.Add(in)
	}
	f.Fuzz(func(t *testing.T, in string) {
		var m map[string]any
		if json.Unmarshal([]byte(in), &m) != nil || m == nil {
			t.Skip() // only valid JSON objects reach the adapter
		}
		out, err := rewriteTopLevel([]byte(in), testSet)
		if err != nil {
			t.Fatalf("valid object rejected: %v\n%q", err, in)
		}
		if got, want := decode(t, out), reference(t, []byte(in), testSet); !reflect.DeepEqual(got, want) {
			t.Fatalf("mismatch for %q:\n got  %v\n want %v", in, got, want)
		}
	})
}

// TestBuildRequestBody: the body the backend receives, end to end.
func TestBuildRequestBody(t *testing.T) {
	bk := New(Options{Name: "x", BaseURL: "http://127.0.0.1:1", InjectIncludeUsage: true, UpstreamModel: map[string]string{"public": "internal"}})
	r, err := bk.buildRequest(context.Background(), ports.ChatRequest{
		Model: "public", Stream: true, MaxTokens: 128,
		Body: []byte(`{"model":"public","max_tokens":999999,"messages":[{"role":"user","content":"hi"}],"top_p":0.5}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	got := decode(t, b)
	want := map[string]any{
		"model": "internal", "stream": true, "max_tokens": float64(128), "top_p": 0.5,
		"stream_options": map[string]any{"include_usage": true},
		"messages":       []any{map[string]any{"role": "user", "content": "hi"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("backend body:\n got  %v\n want %v", got, want)
	}
}

// BenchmarkBuildRequest measures building the upstream request body.
// 2026-12-01, i7-14650HX: the old decode-to-map + json.Marshal took about
// 8.7 µs (1 KB), 83 µs (16 KB) and 655 µs (128 KB).
func BenchmarkBuildRequest(b *testing.B) {
	bk := New(Options{Name: "x", BaseURL: "http://127.0.0.1:1", InjectIncludeUsage: true, UpstreamModel: map[string]string{"public": "internal"}})
	for _, size := range []int{1 << 10, 16 << 10, 128 << 10} {
		text := strings.Repeat("Xin chào, đây là một câu hỏi tiếng Việt. ", size/45+1)[:size]
		body, _ := json.Marshal(map[string]any{
			"model": "public", "stream": true, "temperature": 0.7, "max_tokens": 256,
			"messages": []map[string]string{{"role": "system", "content": "You are a helpful assistant."}, {"role": "user", "content": text}},
		})
		req := ports.ChatRequest{Model: "public", Stream: true, MaxTokens: 256, Body: body}
		b.Run(fmt.Sprintf("%dKB", size>>10), func(b *testing.B) {
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := bk.buildRequest(context.Background(), req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
