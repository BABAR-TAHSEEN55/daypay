package postgres

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// MaxAttempts is how many times Retry runs a transaction before giving up.
const MAX_ATTEMPTS = 5

// retry runs fn, which must run one whoe database transactions, and runs it
// again when postgres avborted it with a serialization failure or a deadlock.
// Both mean nothing happened, so another attempt is safe, as long as fn has no
// side effectgs outside the transatctions it gives after MaxAttempts

func Retry(ctx context.Context, fn func() error) error {
	backoff := 10 * time.Millisecond
	for attempt := 1; ; attempt++ {
		err := fn() // the transactions
		// if success or if retyable returned vailed in success case it returns nil otherwise some error
		if err == nil || !retryable(err) {
			return err
		}

		if attempt == MAX_ATTEMPTS {
			return fmt.Errorf("gave up after %d attempts: %w", attempt, err)
		}
		select {
		case <-time.After(rand.N(backoff)):
		case <-ctx.Done():
			return err
		}
		backoff *= 2
	}
}

func retryable(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return false
	}
	switch pgErr.Code {
	case "40001", "40P01": // serialization_failure, deadlock_detected
		return true
	}
	return false
}
