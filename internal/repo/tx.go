package repo

import (
	"context"
	"errors"
	"math/rand"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const maxTxAttempts = 3

// inTx runs fn in a transaction and runs it again when PostgreSQL rolled it back
// for a deadlock or a serialization conflict. fn may run more than once, so it
// must reset whatever it writes outside the transaction.
func inTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	for attempt := 1; ; attempt++ {
		err := GetDB().WithContext(ctx).Transaction(fn)
		if err == nil || attempt == maxTxAttempts || !isRetryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(attempt*10+rand.Intn(20)) * time.Millisecond):
		}
	}
}

func isRetryable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "40001")
}
