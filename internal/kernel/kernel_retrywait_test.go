package kernel_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestRetryWaitEndsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := kernel.RetryWait(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("RetryWait(cancelled, 1h) = %v, want context.Canceled", err)
	}
}

func TestRetryWaitReturnsNilAfterTheWait(t *testing.T) {
	start := time.Now()
	if err := kernel.RetryWait(context.Background(), 20*time.Millisecond); err != nil {
		t.Fatalf("RetryWait(20ms) = %v, want nil", err)
	}
	if d := time.Since(start); d < 20*time.Millisecond {
		t.Fatalf("RetryWait(20ms) returned after %v", d)
	}
}
