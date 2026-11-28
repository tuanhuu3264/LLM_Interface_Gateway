// Package tokenize is a pure-Go (no cgo) byte-level BPE tokenizer that reads a
// Hugging Face tokenizer.json. It exists for one job: when a backend does not
// report usage, the gateway still bills a token count close to the backend's
// (within 2%, AC-41b).
//
// It supports the GPT-2/Qwen family: a Split pre-tokenizer with a regular
// expression, the byte-level alphabet, ranked merges and added (special)
// tokens. Known limits, documented rather than hidden:
//   - the NFC normalizer of tokenizer.json is always applied (other normalizers
//     are ignored);
//   - only the Qwen chat template is implemented (see RenderQwenChat).
package tokenize

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
	"golang.org/x/text/unicode/norm"
)

type pair struct{ a, b string }

// Tokenizer is safe for concurrent use.
type Tokenizer struct {
	vocab    map[string]int
	ranks    map[pair]int
	added    map[string]int
	addedKey []string // added tokens, longest first
	split    *regexp2.Regexp
	byteMap  [256]string

	cacheMu sync.RWMutex
	cache   map[string][]int // pre-token (byte-mapped) -> ids
}

// maxCacheEntries bounds the word cache so adversarial input cannot grow it
// without limit.
const maxCacheEntries = 50_000

type file struct {
	AddedTokens []struct {
		ID      int    `json:"id"`
		Content string `json:"content"`
	} `json:"added_tokens"`
	PreTokenizer json.RawMessage `json:"pre_tokenizer"`
	Model        struct {
		Type   string          `json:"type"`
		Vocab  map[string]int  `json:"vocab"`
		Merges json.RawMessage `json:"merges"`
	} `json:"model"`
}

type preTok struct {
	Type          string   `json:"type"`
	Pretokenizers []preTok `json:"pretokenizers"`
	Pattern       struct {
		Regex string `json:"Regex"`
	} `json:"pattern"`
}

// LoadFile reads a tokenizer.json from disk.
func LoadFile(path string) (*Tokenizer, error) {
	f, err := os.Open(path) // #nosec G304 -- operator-supplied tokenizer path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Load(f)
}

// Load parses a tokenizer.json.
func Load(r io.Reader) (*Tokenizer, error) {
	var f file
	if err := json.NewDecoder(r).Decode(&f); err != nil {
		return nil, fmt.Errorf("tokenizer.json: %w", err)
	}
	if f.Model.Type != "BPE" {
		return nil, fmt.Errorf("tokenizer.json: model type %q is not BPE", f.Model.Type)
	}
	t := &Tokenizer{
		vocab: f.Model.Vocab, added: map[string]int{}, ranks: map[pair]int{}, cache: map[string][]int{},
	}

	merges, err := parseMerges(f.Model.Merges)
	if err != nil {
		return nil, err
	}
	for rank, m := range merges {
		t.ranks[m] = rank
	}
	for _, a := range f.AddedTokens {
		t.added[a.Content] = a.ID
		t.addedKey = append(t.addedKey, a.Content)
	}
	sort.Slice(t.addedKey, func(i, j int) bool { return len(t.addedKey[i]) > len(t.addedKey[j]) })

	pattern, err := findSplitRegex(f.PreTokenizer)
	if err != nil {
		return nil, err
	}
	t.split, err = regexp2.Compile(pattern, regexp2.None)
	if err != nil {
		return nil, fmt.Errorf("tokenizer.json: split pattern: %w", err)
	}
	t.byteMap = byteToUnicode()
	return t, nil
}

// parseMerges accepts both formats: "a b" strings and ["a","b"] pairs.
func parseMerges(raw json.RawMessage) ([]pair, error) {
	var asStrings []string
	if json.Unmarshal(raw, &asStrings) == nil {
		out := make([]pair, 0, len(asStrings))
		for _, s := range asStrings {
			a, b, ok := strings.Cut(s, " ")
			if !ok {
				return nil, fmt.Errorf("tokenizer.json: bad merge %q", s)
			}
			out = append(out, pair{a, b})
		}
		return out, nil
	}
	var asPairs [][2]string
	if err := json.Unmarshal(raw, &asPairs); err != nil {
		return nil, errors.New("tokenizer.json: merges are neither strings nor pairs")
	}
	out := make([]pair, 0, len(asPairs))
	for _, p := range asPairs {
		out = append(out, pair{p[0], p[1]})
	}
	return out, nil
}

func findSplitRegex(raw json.RawMessage) (string, error) {
	var p preTok
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", fmt.Errorf("tokenizer.json: pre_tokenizer: %w", err)
	}
	var walk func(preTok) string
	walk = func(p preTok) string {
		if p.Type == "Split" && p.Pattern.Regex != "" {
			return p.Pattern.Regex
		}
		for _, c := range p.Pretokenizers {
			if r := walk(c); r != "" {
				return r
			}
		}
		return ""
	}
	if r := walk(p); r != "" {
		return r, nil
	}
	return "", errors.New("tokenizer.json: no Split pre-tokenizer with a regex")
}

// byteToUnicode is the GPT-2 table that maps every byte to a printable rune.
func byteToUnicode() [256]string {
	var out [256]string
	// Printable bytes map to themselves; the others to U+0100 and up.
	next := rune(256)
	for b := 0; b < 256; b++ {
		r := rune(b) // #nosec G115 -- b < 256
		if (r >= '!' && r <= '~') || (r >= '¡' && r <= '¬') || (r >= '®' && r <= 'ÿ') {
			out[b] = string(r)
		} else {
			out[b] = string(next)
			next++
		}
	}
	return out
}

// Encode returns the token ids of text.
func (t *Tokenizer) Encode(text string) []int {
	// The tokenizer.json normalizer is NFC: decomposed Vietnamese ("e" plus
	// combining marks) must count the same as the precomposed letter.
	text = norm.NFC.String(text)
	var ids []int
	for len(text) > 0 {
		idx, tok := t.nextAdded(text)
		if idx < 0 {
			ids = t.encodePlain(ids, text)
			break
		}
		ids = t.encodePlain(ids, text[:idx])
		ids = append(ids, t.added[tok])
		text = text[idx+len(tok):]
	}
	return ids
}

// Count returns the number of tokens in text.
func (t *Tokenizer) Count(text string) int { return len(t.Encode(text)) }

// nextAdded finds the earliest added token in text (longest wins on a tie).
func (t *Tokenizer) nextAdded(text string) (int, string) {
	if !strings.ContainsAny(text, "<") {
		return -1, ""
	}
	best, bestTok := -1, ""
	for _, a := range t.addedKey {
		if i := strings.Index(text, a); i >= 0 && (best < 0 || i < best) {
			best, bestTok = i, a
		}
	}
	return best, bestTok
}

// encodePlain tokenizes text that contains no added tokens.
func (t *Tokenizer) encodePlain(ids []int, text string) []int {
	if text == "" {
		return ids
	}
	m, err := t.split.FindStringMatch(text)
	for err == nil && m != nil {
		ids = t.encodeWord(ids, m.String())
		m, err = t.split.FindNextMatch(m)
	}
	return ids
}

// encodeWord maps the bytes of one pre-token to the byte-level alphabet and
// applies the BPE merges.
func (t *Tokenizer) encodeWord(ids []int, word string) []int {
	var sb strings.Builder
	for i := 0; i < len(word); i++ {
		sb.WriteString(t.byteMap[word[i]])
	}
	mapped := sb.String()

	t.cacheMu.RLock()
	hit, ok := t.cache[mapped]
	t.cacheMu.RUnlock()
	if ok {
		return append(ids, hit...)
	}

	parts := make([]string, 0, len(mapped))
	for _, r := range mapped {
		parts = append(parts, string(r))
	}
	for len(parts) > 1 {
		bestRank, bestAt := -1, -1
		for i := 0; i < len(parts)-1; i++ {
			if r, ok := t.ranks[pair{parts[i], parts[i+1]}]; ok && (bestRank < 0 || r < bestRank) {
				bestRank, bestAt = r, i
			}
		}
		if bestAt < 0 {
			break
		}
		// Merge every occurrence of the best pair in one pass.
		a, b := parts[bestAt], parts[bestAt+1]
		merged := parts[:0:0]
		for i := 0; i < len(parts); i++ {
			if i < len(parts)-1 && parts[i] == a && parts[i+1] == b {
				merged = append(merged, a+b)
				i++
			} else {
				merged = append(merged, parts[i])
			}
		}
		parts = merged
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		if id, ok := t.vocab[p]; ok {
			out = append(out, id)
		}
		// A piece missing from the vocabulary cannot happen with a byte-level
		// vocabulary; skipping it keeps the count defined if it ever does.
	}
	t.cacheMu.Lock()
	if len(t.cache) < maxCacheEntries {
		t.cache[mapped] = out
	}
	t.cacheMu.Unlock()
	return append(ids, out...)
}
