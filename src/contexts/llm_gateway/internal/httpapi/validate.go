package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

var validRoles = map[string]bool{"system": true, "user": true, "assistant": true, "tool": true, "developer": true}

type chatBody struct {
	Model         jsonString      `json:"model"`
	Messages      *[]chatMessage  `json:"messages"`
	Stream        jsonBool        `json:"stream"`
	MaxTokens     jsonInt         `json:"max_tokens"`
	StreamOptions json.RawMessage `json:"stream_options"`
}

type chatMessage struct {
	Role    jsonString     `json:"role"`
	Content messageContent `json:"content"`
}

func parseChat(body []byte, defaultMaxTokens func(model string) int) (ports.ChatRequest, *apierror.Error) {
	var req ports.ChatRequest
	if i := bytes.IndexFunc(body, notSpace); i < 0 || body[i] != '{' {
		return req, apierror.Invalid("", "request body must be a JSON object")
	}
	var b chatBody
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(body, &b); err != nil {
		if !errors.As(err, &typeErr) || !strings.HasPrefix(typeErr.Field, "messages") {
			return req, apierror.Invalid("", "request body must be a JSON object")
		}
	}
	req.Body = body

	if b.Model.bad || b.Model.s == "" {
		return req, apierror.Invalid("model", "model is required and must be a non-empty string")
	}
	req.Model = b.Model.s

	if typeErr != nil {
		return req, apierror.Invalid("messages", "messages must be an array of {role, content}")
	}
	if b.Messages == nil {
		return req, apierror.Invalid("messages", "messages is required")
	}
	msgs := *b.Messages
	if len(msgs) == 0 {
		return req, apierror.Invalid("messages", "messages must not be empty")
	}
	req.Messages = make([]ports.ChatMessage, 0, len(msgs))
	for i, m := range msgs {
		if m.Role.bad || !validRoles[m.Role.s] {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].role", i), "role must be system, user, assistant, tool or developer")
		}
		if !m.Content.set || m.Content.bad {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].content", i), "content must be a string or an array of text parts")
		}
		req.Messages = append(req.Messages, ports.ChatMessage{Role: m.Role.s, Content: m.Content.text})
	}

	if b.Stream.bad {
		return req, apierror.Invalid("stream", "stream must be a boolean")
	}
	req.Stream = b.Stream.v

	if b.MaxTokens.set {
		if b.MaxTokens.bad || b.MaxTokens.v <= 0 {
			return req, apierror.Invalid("max_tokens", "max_tokens must be a positive integer")
		}
		req.MaxTokens = b.MaxTokens.v
	} else {
		// The upstream adapter writes this default into the body it sends.
		req.MaxTokens = defaultMaxTokens(req.Model)
	}

	if v := b.StreamOptions; v != nil && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		var so struct {
			IncludeUsage bool `json:"include_usage"`
		}
		if err := json.Unmarshal(v, &so); err != nil {
			return req, apierror.Invalid("stream_options", "stream_options must be an object with a boolean include_usage")
		}
		req.ClientWantsUsage = so.IncludeUsage
	}
	return req, nil
}

func notSpace(r rune) bool { return r != ' ' && r != '\t' && r != '\n' && r != '\r' }

func isNull(b []byte) bool { return string(b) == "null" }

type jsonString struct {
	s   string
	bad bool
}

func (j *jsonString) UnmarshalJSON(b []byte) error {
	switch {
	case isNull(b):
	case len(b) > 0 && b[0] == '"':
		j.s, j.bad = unquote(b)
	default:
		j.bad = true
	}
	return nil
}

type jsonBool struct {
	v   bool
	bad bool
}

func (j *jsonBool) UnmarshalJSON(b []byte) error {
	switch string(b) {
	case "true":
		j.v = true
	case "false", "null":
	default:
		j.bad = true
	}
	return nil
}

type jsonInt struct {
	v        int
	set, bad bool
}

func (j *jsonInt) UnmarshalJSON(b []byte) error {
	j.set = true
	if isNull(b) || json.Unmarshal(b, &j.v) != nil {
		j.bad = true
	}
	return nil
}

type messageContent struct {
	text     string
	set, bad bool
}

func (c *messageContent) UnmarshalJSON(b []byte) error {
	c.set = true
	switch {
	case isNull(b):
	case len(b) > 0 && b[0] == '"':
		c.text, c.bad = unquote(b)
	case len(b) > 0 && b[0] == '[':
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(b, &parts) != nil || len(parts) == 0 {
			c.bad = true
			return nil
		}
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p.Text)
		}
		c.text = sb.String()
	default:
		c.bad = true
	}
	return nil
}

func unquote(b []byte) (s string, bad bool) {
	inner := b[1 : len(b)-1]
	if bytes.IndexByte(inner, '\\') < 0 && utf8.Valid(inner) {
		return string(inner), false
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return "", true
	}
	return s, false
}
