package domain

import (
	"context"
	"time"
)

// TxRunner runs fn in one write transaction carried in ctx. Repositories called with that
// ctx use the transaction. A nested WithinTx joins the outer one (no savepoint): return
// its error instead of swallowing it, or its partial writes commit with the outer call.
// fn's error or panic rolls everything back. Do not keep ctx after fn returns (e.g. in a
// goroutine): its transaction is over.
type TxRunner interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Clock returns the current time. Core code takes one instead of calling time.Now, so
// expiry, lockout and timeouts can be tested with a fixed time.
type Clock func() time.Time

// SystemClock is the production Clock: the wall clock in UTC.
func SystemClock() time.Time { return time.Now().UTC() }
