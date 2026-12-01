package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

func legacyParseChat(body []byte, defaultMaxTokens func(string) int) (ports.ChatRequest, *apierror.Error) {
	var req ports.ChatRequest
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return req, apierror.Invalid("", "request body must be a JSON object")
	}
	if err := json.Unmarshal(raw["model"], &req.Model); err != nil || req.Model == "" {
		return req, apierror.Invalid("model", "")
	}
	rawMsgs, ok := raw["messages"]
	if !ok {
		return req, apierror.Invalid("messages", "")
	}
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil {
		return req, apierror.Invalid("messages", "")
	}
	if len(msgs) == 0 {
		return req, apierror.Invalid("messages", "")
	}
	for i, m := range msgs {
		if !validRoles[m.Role] {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].role", i), "")
		}
		text, err := legacyContentText(m.Content)
		if err != nil {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].content", i), "")
		}
		req.Messages = append(req.Messages, ports.ChatMessage{Role: m.Role, Content: text})
	}
	if v, ok := raw["stream"]; ok {
		if err := json.Unmarshal(v, &req.Stream); err != nil {
			return req, apierror.Invalid("stream", "")
		}
	}
	if v, ok := raw["max_tokens"]; ok {
		if err := json.Unmarshal(v, &req.MaxTokens); err != nil || req.MaxTokens <= 0 {
			return req, apierror.Invalid("max_tokens", "")
		}
	} else if d := defaultMaxTokens(req.Model); d > 0 {
		req.MaxTokens = d
	}
	if v, ok := raw["stream_options"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		var so struct {
			IncludeUsage bool `json:"include_usage"`
		}
		if err := json.Unmarshal(v, &so); err != nil {
			return req, apierror.Invalid("stream_options", "")
		}
		req.ClientWantsUsage = so.IncludeUsage
	}
	return req, nil
}

func legacyContentText(raw json.RawMessage) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 {
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p.Text)
		}
		return sb.String(), nil
	}
	return "", fmt.Errorf("bad content")
}

func defaults(string) int { return 1024 }

const msgOK = `"messages":[{"role":"user","content":"hi"}]`

var parseCases = map[string]string{
	"minimal":                `{"model":"m",` + msgOK + `}`,
	"with spaces":            " \n {\"model\" : \"m\" ,\n " + msgOK + " } ",
	"all fields":             `{"model":"m",` + msgOK + `,"stream":true,"max_tokens":64,"stream_options":{"include_usage":true},"temperature":0.3}`,
	"unknown fields":         `{"model":"m",` + msgOK + `,"tools":[{"type":"function"}],"top_p":0.9,"user":"u1"}`,
	"content array":          `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url","image_url":{"url":"x"}},{"type":"text","text":"b"}]}]}`,
	"content null":           `{"model":"m","messages":[{"role":"assistant","content":null}]}`,
	"content escapes":        `{"model":"m","messages":[{"role":"user","content":"line\nnext \"q\" \u00e9 \ud83c\udf38"}]}`,
	"content vietnamese":     `{"model":"m","messages":[{"role":"user","content":"Xin chào 🌸 tiếng Việt"}]}`,
	"many messages":          `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"u"},{"role":"assistant","content":"a"},{"role":"tool","content":"t"},{"role":"developer","content":"d"}]}`,
	"stream false":           `{"model":"m",` + msgOK + `,"stream":false}`,
	"stream null":            `{"model":"m",` + msgOK + `,"stream":null}`,
	"stream_options null":    `{"model":"m",` + msgOK + `,"stream_options":null}`,
	"stream_options false":   `{"model":"m",` + msgOK + `,"stream_options":{"include_usage":false}}`,
	"not json":               `{oops`,
	"array body":             `[1,2]`,
	"string body":            `"x"`,
	"null body":              `null`,
	"empty object":           `{}`,
	"no model":               `{` + msgOK + `}`,
	"model empty":            `{"model":"",` + msgOK + `}`,
	"model null":             `{"model":null,` + msgOK + `}`,
	"model number":           `{"model":5,` + msgOK + `}`,
	"no messages":            `{"model":"m"}`,
	"messages empty":         `{"model":"m","messages":[]}`,
	"messages not array":     `{"model":"m","messages":5}`,
	"messages of strings":    `{"model":"m","messages":["x"]}`,
	"bad role":               `{"model":"m","messages":[{"role":"bot","content":"x"}]}`,
	"role missing":           `{"model":"m","messages":[{"content":"x"}]}`,
	"second role bad":        `{"model":"m","messages":[{"role":"user","content":"x"},{"role":"bot","content":"y"}]}`,
	"content missing":        `{"model":"m","messages":[{"role":"user"}]}`,
	"content number":         `{"model":"m","messages":[{"role":"user","content":5}]}`,
	"content empty array":    `{"model":"m","messages":[{"role":"user","content":[]}]}`,
	"content object":         `{"model":"m","messages":[{"role":"user","content":{"a":1}}]}`,
	"bad stream":             `{"model":"m",` + msgOK + `,"stream":"yes"}`,
	"bad max":                `{"model":"m",` + msgOK + `,"max_tokens":-1}`,
	"max zero":               `{"model":"m",` + msgOK + `,"max_tokens":0}`,
	"max float":              `{"model":"m",` + msgOK + `,"max_tokens":1.5}`,
	"max string":             `{"model":"m",` + msgOK + `,"max_tokens":"9"}`,
	"max null":               `{"model":"m",` + msgOK + `,"max_tokens":null}`,
	"bad stream_options":     `{"model":"m",` + msgOK + `,"stream_options":5}`,
	"bad include_usage":      `{"model":"m",` + msgOK + `,"stream_options":{"include_usage":"y"}}`,
	"model bad and msgs bad": `{"model":5,"messages":5}`,
	"no model, msgs bad":     `{"messages":5}`,
	"trailing garbage":       `{"model":"m",` + msgOK + `} x`,
}

func TestParseChatMatchesLegacy(t *testing.T) {
	for name, body := range parseCases {
		got, gotErr := parseChat([]byte(body), defaults)
		want, wantErr := legacyParseChat([]byte(body), defaults)
		if (gotErr == nil) != (wantErr == nil) {
			t.Errorf("%s: error = %v, legacy error = %v", name, gotErr, wantErr)
			continue
		}
		if gotErr != nil {
			if gotErr.Param != wantErr.Param {
				t.Errorf("%s: param = %q, legacy param = %q", name, gotErr.Param, wantErr.Param)
			}
			continue
		}
		got.Body = nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got    %+v\n legacy %+v", name, got, want)
		}
	}
}
func FuzzParseChatMatchesLegacy(f *testing.F) {
	for _, body := range parseCases {
		f.Add(body)
	}
	f.Fuzz(func(t *testing.T, body string) {
		if hitsKnownDifference(body) {
			t.Skip()
		}
		got, gotErr := parseChat([]byte(body), defaults)
		want, wantErr := legacyParseChat([]byte(body), defaults)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("%q: error = %v, legacy error = %v", body, gotErr, wantErr)
		}
		if gotErr != nil {
			if gotErr.Param != wantErr.Param {
				t.Fatalf("%q: param = %q, legacy param = %q", body, gotErr.Param, wantErr.Param)
			}
			return
		}
		got.Body = nil
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%q:\n got    %+v\n legacy %+v", body, got, want)
		}
	})
}

func hitsKnownDifference(body string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &top) != nil {
		return false
	}
	caseVariant := func(m map[string]json.RawMessage, names ...string) bool {
		for k := range m {
			for _, n := range names {
				if k != n && strings.EqualFold(k, n) {
					return true
				}
			}
		}
		return false
	}
	if caseVariant(top, "model", "messages", "stream", "max_tokens", "stream_options") {
		return true
	}
	if v, ok := top["messages"]; ok && string(bytes.TrimSpace(v)) == "null" {
		return true
	}
	var msgs []map[string]json.RawMessage
	if json.Unmarshal(top["messages"], &msgs) == nil {
		for _, m := range msgs {
			if caseVariant(m, "role", "content", "text") {
				return true
			}
			if r, ok := m["role"]; ok {
				if v := bytes.TrimSpace(r); len(v) > 0 && v[0] != '"' && string(v) != "null" {
					return true // role of a non-string type
				}
			}
		}
	}
	return false
}

func TestParseChatKnownDifferences(t *testing.T) {

	if _, err := parseChat([]byte(`{"model":"m","messages":[{"role":"user","content":"a"},{"role":[],"content":"b"}]}`), defaults); err == nil || err.Param != "messages[1].role" {
		t.Errorf("non-string role: %v, want param messages[1].role", err)
	}

	if _, err := parseChat([]byte(`{"model":"m","messages":null}`), defaults); err == nil || err.Param != "messages" {
		t.Errorf("messages null: %v, want an error on messages", err)
	}

	req, err := parseChat([]byte(`{"Model":"m",`+msgOK+`}`), defaults)
	if err != nil || req.Model != "m" {
		t.Errorf("case-insensitive key: %+v %v", req, err)
	}
}

func TestParseChatKeepsBodyAndDefaultsMaxTokens(t *testing.T) {
	body := []byte(`{"model":"m",` + msgOK + `,"temperature":0.3}`)
	req, err := parseChat(body, defaults)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(req.Body, body) {
		t.Errorf("Body = %s, want the original bytes", req.Body)
	}
	if req.MaxTokens != 1024 {
		t.Errorf("MaxTokens = %d, want the model default 1024", req.MaxTokens)
	}
}
