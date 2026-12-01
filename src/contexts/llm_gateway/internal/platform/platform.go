// Package platform holds the small production implementations of the Clock
// and IDGen ports.
package platform

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"time"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
)

// SystemClock is the wall clock.
type SystemClock struct{}

var _ ports.Clock = SystemClock{}

// Now returns the current time.
func (SystemClock) Now() time.Time { return time.Now() }

// After waits for d.
func (SystemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// UUIDv7 generates time-ordered UUIDs (RFC 9562 version 7).
type UUIDv7 struct {
	// Now is replaceable in tests; nil means time.Now.
	Now func() time.Time
}

var _ ports.IDGen = UUIDv7{}

// NewID returns a new UUIDv7 in canonical text form.
func (g UUIDv7) NewID() string {
	now := time.Now
	if g.Now != nil {
		now = g.Now
	}
	var b [16]byte
	// A failure of the system random source is not recoverable and not expected.
	if _, err := rand.Read(b[:]); err != nil {
		panic("platform: crypto/rand failed: " + err.Error())
	}
	ms := uint64(now().UnixMilli()) // #nosec G115 -- time after 1970 is positive
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], ms)
	copy(b[0:6], ts[2:8])   // the low 48 bits of the millisecond clock
	b[6] = b[6]&0x0f | 0x70 // version 7
	b[8] = b[8]&0x3f | 0x80 // variant 10
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}
