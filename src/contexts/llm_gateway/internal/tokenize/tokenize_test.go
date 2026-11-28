package tokenize

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// The tokenizer file is NOT committed. Tests download it from a pinned Hugging
// Face revision, verify its sha256 (security S-10) and cache it outside the
// repository, in the user cache directory.
//
// Both values below were read from Hugging Face (Qwen/Qwen2.5-0.5B-Instruct,
// the model API for the commit id and the downloaded tokenizer.json for its
// sha256) on 2026-11-28 by the dev agent. TODO(owner): verify them at review,
// for example `git ls-remote https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct HEAD`
// and `sha256sum tokenizer.json`. While either is empty the tests that need the
// tokenizer skip and no network access happens.
const (
	tokRevision = "7ae557604adf67be50417f59c2c2f167def9a775"
	tokSHA256   = "c0382117ea329cdf097041132f6d735924b697924d6f6fc3945713e96ce87539"
	tokURL      = "https://huggingface.co/Qwen/Qwen2.5-0.5B-Instruct/resolve/" + tokRevision + "/tokenizer.json"
)

// loadTokenizer returns the pinned tokenizer, or skips the test when it is
// offline. A checksum mismatch is a hard failure, never a skip.
func loadTokenizer(tb testing.TB) *Tokenizer {
	tb.Helper()
	if tokRevision == "" || tokSHA256 == "" {
		tb.Skip("tokenizer revision and sha256 are not pinned yet: fill tokRevision and tokSHA256 (TODO(owner))")
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		tb.Skipf("no user cache dir to hold the tokenizer: %v", err)
	}
	path := filepath.Join(dir, "llm-inference-gateway", "tokenizer", tokRevision, "tokenizer.json")
	data, err := os.ReadFile(path)
	if err != nil {
		data, err = download(tokURL)
		if err != nil {
			tb.Skipf("tokenizer.json not cached and download failed (offline?): %v", err)
		}
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != tokSHA256 {
		tb.Fatalf("tokenizer.json sha256 = %s, want %s (refusing to use an unexpected file)", got, tokSHA256)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err == nil {
		_ = os.WriteFile(path, data, 0o600)
	}
	t, err := Load(strings.NewReader(string(data)))
	if err != nil {
		tb.Fatal(err)
	}
	return t
}

func download(url string) ([]byte, error) {
	c := &http.Client{Timeout: 60 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

type golden struct {
	Rows [][2]int `json:"rows"`
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if sc.Text() != "" {
			out = append(out, sc.Text())
		}
	}
	return out
}

// TestGoldenAgainstHuggingFace compares token counts of 107 Vietnamese prompts
// (diacritics and emoji) with the Hugging Face reference, both for the plain
// text and for the Qwen-templated chat prompt.
func TestGoldenAgainstHuggingFace(t *testing.T) {
	tok := loadTokenizer(t)
	prompts := readLines(t, "testdata/prompts_vi.txt")
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(prompts) != len(g.Rows) {
		t.Fatalf("%d prompts but %d golden rows", len(prompts), len(g.Rows))
	}
	var wantTotal, gotTotal, exact int
	counter := Counter{T: tok}
	for i, p := range prompts {
		gotText := tok.Count(p)
		gotPrompt, _ := counter.CountPrompt("", []ports.ChatMessage{{Role: "user", Content: p}})
		if gotText == g.Rows[i][0] && gotPrompt == g.Rows[i][1] {
			exact++
		} else {
			t.Errorf("prompt %d %q: text %d (want %d), chat prompt %d (want %d)", i, p, gotText, g.Rows[i][0], gotPrompt, g.Rows[i][1])
		}
		wantTotal += g.Rows[i][1]
		gotTotal += gotPrompt
	}
	diff := float64(gotTotal-wantTotal) / float64(wantTotal) * 100
	t.Logf("total prompt tokens: got %d, reference %d, difference %.3f%%; exact matches %d/%d", gotTotal, wantTotal, diff, exact, len(prompts))
	if diff > 2 || diff < -2 {
		t.Fatalf("total differs by %.2f%%, limit is 2%%", diff)
	}
}

func TestSpecialTokensAreSingleIDs(t *testing.T) {
	tok := loadTokenizer(t)
	ids := tok.Encode("<|im_start|>user\nhi<|im_end|>")
	if len(ids) != 5 || ids[0] != 151644 || ids[len(ids)-1] != 151645 {
		t.Fatalf("ids = %v", ids)
	}
}

func TestRenderQwenChat(t *testing.T) {
	got := RenderQwenChat([]ports.ChatMessage{{Role: "user", Content: "hi"}})
	want := "<|im_start|>system\nYou are Qwen, created by Alibaba Cloud. You are a helpful assistant.<|im_end|>\n<|im_start|>user\nhi<|im_end|>\n<|im_start|>assistant\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	withSys := RenderQwenChat([]ports.ChatMessage{{Role: "system", Content: "S"}, {Role: "user", Content: "u"}})
	if strings.Contains(withSys, "Alibaba") {
		t.Fatal("default system prompt must not be added when the caller sent one")
	}
}

// TestNFCMakesDecomposedAndPrecomposedEqual needs no download: it builds a tiny
// byte-level tokenizer with no merges, so the token count equals the number of
// UTF-8 bytes. Precomposed "ệ" is 3 bytes; decomposed (e + U+0323 + U+0302) is
// 5 bytes. With NFC both must count 3.
func TestNFCMakesDecomposedAndPrecomposedEqual(t *testing.T) {
	vocab := map[string]int{}
	for i, s := range byteToUnicode() {
		vocab[s] = i
	}
	raw, err := json.Marshal(map[string]any{
		"added_tokens":  []any{},
		"pre_tokenizer": map[string]any{"type": "Split", "pattern": map[string]string{"Regex": `[\s\S]`}},
		"model":         map[string]any{"type": "BPE", "vocab": vocab, "merges": []string{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := Load(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	pre, dec := "ệ", "ệ"
	if len(pre) == len(dec) {
		t.Fatal("test strings must differ in bytes")
	}
	if a, b := tok.Count(pre), tok.Count(dec); a != 3 || b != 3 {
		t.Fatalf("precomposed = %d tokens, decomposed = %d tokens, want 3 and 3", a, b)
	}
	if len(tok.Encode("Việt Nam")) != len(tok.Encode("Việt Nam")) {
		t.Fatal("a decomposed word must count like its precomposed form")
	}
}

func TestLoadRejectsNonBPE(t *testing.T) {
	if _, err := Load(strings.NewReader(`{"model":{"type":"Unigram"}}`)); err == nil {
		t.Fatal("expected an error for a non-BPE model")
	}
}

func BenchmarkCountPrompt1000Tokens(b *testing.B) {
	tok := loadTokenizer(b)
	text := strings.Repeat("Hôm nay trời đẹp, chúng ta cùng đi dạo quanh hồ Gươm nhé. ", 60)
	n := tok.Count(text)
	b.Logf("benchmark text has %d tokens", n)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tok.Count(text)
	}
}
