package platform

import (
	"regexp"
	"testing"
	"time"
)

var uuid7 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestUUIDv7Format(t *testing.T) {
	g := UUIDv7{}
	seen := map[string]bool{}
	for i := 0; i < 1000; i++ {
		id := g.NewID()
		if !uuid7.MatchString(id) {
			t.Fatalf("not a UUIDv7: %s", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
}

func TestUUIDv7IsTimeOrdered(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	a := UUIDv7{Now: func() time.Time { return t0 }}.NewID()
	b := UUIDv7{Now: func() time.Time { return t0.Add(time.Second) }}.NewID()
	if a >= b {
		t.Fatalf("ids not ordered: %s >= %s", a, b)
	}
}
