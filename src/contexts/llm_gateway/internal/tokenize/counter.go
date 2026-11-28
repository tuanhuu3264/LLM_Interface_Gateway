package tokenize

import (
	"strings"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// qwenDefaultSystem is what the Qwen2.5 chat template inserts when the
// conversation has no system message.
const qwenDefaultSystem = "You are Qwen, created by Alibaba Cloud. You are a helpful assistant."

// RenderQwenChat renders messages the way the Qwen2.5 chat template does, with
// add_generation_prompt=true. Tool calls are not supported.
func RenderQwenChat(msgs []ports.ChatMessage) string {
	var sb strings.Builder
	if len(msgs) == 0 || msgs[0].Role != "system" {
		sb.WriteString("<|im_start|>system\n" + qwenDefaultSystem + "<|im_end|>\n")
	}
	for _, m := range msgs {
		sb.WriteString("<|im_start|>" + m.Role + "\n" + m.Content + "<|im_end|>\n")
	}
	sb.WriteString("<|im_start|>assistant\n")
	return sb.String()
}

// Counter implements ports.TokenCounter on top of a Tokenizer.
type Counter struct{ T *Tokenizer }

var _ ports.TokenCounter = Counter{}

// CountPrompt counts the tokens of the rendered chat prompt.
func (c Counter) CountPrompt(_ string, msgs []ports.ChatMessage) (int, error) {
	return c.T.Count(RenderQwenChat(msgs)), nil
}

// CountText counts the tokens of generated text.
func (c Counter) CountText(_ string, text string) (int, error) {
	return c.T.Count(text), nil
}
