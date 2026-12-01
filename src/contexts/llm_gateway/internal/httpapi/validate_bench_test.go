package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// benchChatBody builds a chat request whose user message is about size bytes.
func benchChatBody(size int) []byte {
	text := strings.Repeat("Xin chào, đây là một câu hỏi tiếng Việt. ", size/45+1)[:size]
	b, _ := json.Marshal(map[string]any{
		"model": "qwen2.5-0.5b", "stream": true, "temperature": 0.7, "max_tokens": 256,
		"stream_options": map[string]bool{"include_usage": true},
		"messages": []map[string]string{
			{"role": "system", "content": "You are a helpful assistant."},
			{"role": "user", "content": text},
		},
	})
	return b
}

// BenchmarkParseChat measures request parsing on the hot path.
// 2026-12-01, i7-14650HX: the old multi-pass parser took about 22 µs (1 KB),
// 237 µs (16 KB) and 1.86 ms (128 KB).
func BenchmarkParseChat(b *testing.B) {
	for _, size := range []int{1 << 10, 16 << 10, 128 << 10} {
		in := benchChatBody(size)
		b.Run(fmt.Sprintf("%dKB", size>>10), func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := parseChat(in, defaults); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
