package sqlite

import (
	"context"

	"gorm.io/gorm"
)

// txKey is the context key under which WithinTx stores the open transaction.
type txKey struct{}

// txState is the open transaction and the work waiting for its commit.
type txState struct {
	db    *gorm.DB
	after []func()
}

// TxRunner implements domain.TxRunner on the database. The pool has a single connection
// (see Open), so a transaction owns it until it ends: writes are serialised, and code
// inside fn must reach the database through conn(ctx, …), never the root handle, or it
// waits for the connection forever.
type TxRunner struct{ db *gorm.DB }

// NewTxRunner returns a TxRunner on db.
func NewTxRunner(db *gorm.DB) *TxRunner { return &TxRunner{db: db} }

// WithinTx runs fn in a transaction carried in ctx. It commits when fn returns nil and
// rolls back otherwise. Inside an outer transaction it reuses it: the outer call decides.
// Functions registered with AfterCommit run after the commit, in registration order,
// once the connection is free again.
func (r *TxRunner) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(*txState); ok {
		return fn(ctx)
	}
	st := &txState{}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		st.db = tx
		return fn(context.WithValue(ctx, txKey{}, st))
	})
	if err != nil {
		return err
	}
	for _, f := range st.after {
		f()
	}
	return nil
}

// AfterCommit runs fn once the transaction in ctx commits, and drops it on rollback.
// Outside a transaction fn runs at once. Call it from the goroutine running the
// transaction.
func (r *TxRunner) AfterCommit(ctx context.Context, fn func()) {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		st.after = append(st.after, fn)
		return
	}
	fn()
}

// conn returns the transaction carried in ctx, or root outside one, bound to ctx either
// way. It is the only way repositories reach the database.
func conn(ctx context.Context, root *gorm.DB) *gorm.DB {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		return st.db.WithContext(ctx)
	}
	return root.WithContext(ctx)
}
