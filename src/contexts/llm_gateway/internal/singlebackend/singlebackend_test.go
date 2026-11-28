package singlebackend

import (
	"context"
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

type fake struct{ ports.Backend }

func (fake) Name() string { return "known" }

func TestRouterContract(t *testing.T) {
	r := New(map[string]ports.Backend{"m1": fake{}})
	porttest.Router(t, r)
	if _, err := r.Pick(context.Background(), "m1"); err != nil {
		t.Fatal(err)
	}
}
