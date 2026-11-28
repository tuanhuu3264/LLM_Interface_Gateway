// Package idem validates Idempotency-Key headers and hashes request bodies in a
// canonical form. M1 only validates; M3 stores the pair (key, body hash).
package idem

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
)

// ErrInvalidKey is returned for a key that breaks rule G-5.
var ErrInvalidKey = errors.New("Idempotency-Key must be 1-255 printable ASCII characters (0x21-0x7E)")

// ValidateKey checks rule G-5: 1 to 255 characters, each in 0x21..0x7E.
func ValidateKey(k string) error {
	if len(k) < 1 || len(k) > 255 {
		return ErrInvalidKey
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x21 || k[i] > 0x7e {
			return ErrInvalidKey
		}
	}
	return nil
}

// BodyHash returns the sha256 of the canonical form of a JSON body, so two
// bodies that differ only in whitespace or key order hash the same. Numbers
// keep their original text. It fails when body is not valid JSON.
func BodyHash(body []byte) ([32]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return [32]byte{}, err
	}
	// encoding/json writes map keys in sorted order, which makes the form canonical.
	canon, err := json.Marshal(v)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(canon), nil
}
