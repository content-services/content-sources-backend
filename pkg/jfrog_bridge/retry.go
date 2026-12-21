package jfrog_bridge

import (
	"context"
	"errors"
	"time"
)

func retryWithBackoff(ctx context.Context, maxRetries int, fn func() error) error {
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		if err := fn(); err != nil {
			var halt haltRetry
			if errors.As(err, &halt) {
				return halt.error
			}
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

// haltRetry stops retryWithBackoff and returns the wrapped error.
type haltRetry struct{ error }
