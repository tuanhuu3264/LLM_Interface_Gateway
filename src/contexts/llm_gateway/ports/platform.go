package ports

import (
	"context"
	"time"
)

// TokenCounter counts tokens when the backend did not report usage (AC-41b).
type TokenCounter interface {
	// CountPrompt returns the prompt token count for the chat messages of model.
	CountPrompt(model string, messages []ChatMessage) (int, error)
	// CountText returns the token count of generated text.
	CountText(model, text string) (int, error)
}

// Discovery lists the other gateway replicas (M2: DNS on compose, headless
// Service on Kubernetes).
type Discovery interface {
	Peers(ctx context.Context) ([]string, error)
}

// Clock lets tests control time.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// IDGen produces request ids (UUIDv7, time ordered).
type IDGen interface {
	NewID() string
}
