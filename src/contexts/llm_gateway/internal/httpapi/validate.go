package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"llm-inference-gateway/src/contexts/llm_gateway/apierror"
	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

var validRoles = map[string]bool{"system": true, "user": true, "assistant": true, "tool": true, "developer": true}

// parseChat decodes and validates a chat completion body. Errors name the
// offending field in Param so the client knows what to fix (AC-38).
func parseChat(body []byte, defaultMaxTokens func(model string) int) (ports.ChatRequest, *apierror.Error) {
	var req ports.ChatRequest
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return req, apierror.Invalid("", "request body must be a JSON object")
	}
	req.Raw = raw

	if err := json.Unmarshal(raw["model"], &req.Model); err != nil || req.Model == "" {
		return req, apierror.Invalid("model", "model is required and must be a non-empty string")
	}

	rawMsgs, ok := raw["messages"]
	if !ok {
		return req, apierror.Invalid("messages", "messages is required")
	}
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(rawMsgs, &msgs); err != nil {
		return req, apierror.Invalid("messages", "messages must be an array of {role, content}")
	}
	if len(msgs) == 0 {
		return req, apierror.Invalid("messages", "messages must not be empty")
	}
	for i, m := range msgs {
		if !validRoles[m.Role] {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].role", i), "role must be system, user, assistant, tool or developer")
		}
		text, err := contentText(m.Content)
		if err != nil {
			return req, apierror.Invalid(fmt.Sprintf("messages[%d].content", i), err.Error())
		}
		req.Messages = append(req.Messages, ports.ChatMessage{Role: m.Role, Content: text})
	}

	if v, ok := raw["stream"]; ok {
		if err := json.Unmarshal(v, &req.Stream); err != nil {
			return req, apierror.Invalid("stream", "stream must be a boolean")
		}
	}
	if v, ok := raw["max_tokens"]; ok {
		if err := json.Unmarshal(v, &req.MaxTokens); err != nil || req.MaxTokens <= 0 {
			return req, apierror.Invalid("max_tokens", "max_tokens must be a positive integer")
		}
	} else if d := defaultMaxTokens(req.Model); d > 0 {
		req.MaxTokens = d
		raw["max_tokens"] = json.RawMessage(fmt.Sprint(d))
	}
	if v, ok := raw["stream_options"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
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

// contentText accepts a string or an array of {type:"text", text} parts and
// returns the text (used only for token counting).
func contentText(raw json.RawMessage) (string, error) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 {
		var sb strings.Builder
		for _, p := range parts {
			sb.WriteString(p.Text)
		}
		return sb.String(), nil
	}
	return "", fmt.Errorf("content must be a string or an array of text parts")
}
