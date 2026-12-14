package kube

import (
	"context"
	"errors"
	"time"
)

// RetryForbidden rides out the gap between creating the task RoleBinding
// and the authorizer seeing it.
func RetryForbidden(ctx context.Context, do func() error) error {
	for i := 0; ; i++ {
		err := do()
		if !errors.Is(err, ErrForbidden) || i == 10 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
