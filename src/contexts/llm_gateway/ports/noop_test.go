package ports_test

import (
	"testing"

	"llm-inference-gateway/src/contexts/llm_gateway/ports"
	"llm-inference-gateway/src/contexts/llm_gateway/ports/porttest"
)

func TestNoopLimiterContract(t *testing.T) {
	porttest.Limiter(t, ports.NoopLimiter{})
}

func TestNoopStoreContract(t *testing.T) {
	porttest.StartRecordStore(t, ports.NoopStartRecordStore{})
}
