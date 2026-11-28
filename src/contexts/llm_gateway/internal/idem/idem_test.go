package idem

import (
	"strings"
	"testing"
)

func TestValidateKey(t *testing.T) {
	ok := []string{"a", "order-42-try1", strings.Repeat("x", 255), "!~"}
	bad := []string{"", strings.Repeat("x", 256), "has space", "tab\t", "nonascii-é", "ctl\x7f", "new\nline"}
	for _, k := range ok {
		if err := ValidateKey(k); err != nil {
			t.Errorf("%q should be valid: %v", k, err)
		}
	}
	for _, k := range bad {
		if err := ValidateKey(k); err == nil {
			t.Errorf("%q should be invalid", k)
		}
	}
}

func TestBodyHashCanonical(t *testing.T) {
	a, _ := BodyHash([]byte(`{"model":"m","n":1.50,"messages":[{"role":"user","content":"x"}]}`))
	b, _ := BodyHash([]byte("{ \"messages\": [ {\"content\":\"x\", \"role\":\"user\"} ],\n \"n\": 1.50, \"model\":\"m\" }"))
	c, _ := BodyHash([]byte(`{"model":"m","n":1.5,"messages":[{"role":"user","content":"x"}]}`))
	if a != b {
		t.Error("whitespace and key order must not change the hash")
	}
	if a == c {
		t.Error("different number text is a different body")
	}
	if _, err := BodyHash([]byte(`{bad`)); err == nil {
		t.Error("invalid JSON must fail")
	}
}
