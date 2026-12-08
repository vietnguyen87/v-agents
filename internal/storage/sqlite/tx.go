package sqlite

import (
	"context"

	"gorm.io/gorm"
)

// txKey is the context key under which WithinTx stores the open transaction.
type txKey struct{}

// TxRunner implements domain.TxRunner on the database. The pool has a single connection
// (see Open), so a transaction owns it until it ends: writes are serialised, and code
// inside fn must reach the database through conn(ctx, …), never the root handle, or it
// waits for the connection forever.
type TxRunner struct{ db *gorm.DB }

// NewTxRunner returns a TxRunner on db.
func NewTxRunner(db *gorm.DB) *TxRunner { return &TxRunner{db: db} }

// WithinTx runs fn in a transaction carried in ctx. It commits when fn returns nil and
// rolls back otherwise. Inside an outer transaction it reuses it: the outer call decides.
func (r *TxRunner) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{}).(*gorm.DB); ok {
		return fn(ctx)
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(context.WithValue(ctx, txKey{}, tx))
	})
}

// conn returns the transaction carried in ctx, or root outside one, bound to ctx either
// way. It is the only way repositories reach the database.
func conn(ctx context.Context, root *gorm.DB) *gorm.DB {
	if tx, ok := ctx.Value(txKey{}).(*gorm.DB); ok {
		return tx.WithContext(ctx)
	}
	return root.WithContext(ctx)
}
