package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

var _ domain.TxRunner = (*TxRunner)(nil)

func openTx(t *testing.T) (*gorm.DB, *TxRunner) {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	return db, NewTxRunner(db)
}

func setting(ctx context.Context, db *gorm.DB, key string) error {
	return conn(ctx, db).Create(&storage.ApplicationSetting{Key: key, Value: "v", UpdatedAt: time.Now().UTC()}).Error
}

func settings(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&storage.ApplicationSetting{}).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWithinTxCommits(t *testing.T) {
	db, tx := openTx(t)
	err := tx.WithinTx(context.Background(), func(ctx context.Context) error {
		if err := setting(ctx, db, "a"); err != nil {
			return err
		}
		return setting(ctx, db, "b")
	})
	if err != nil || settings(t, db) != 2 {
		t.Fatalf("err %v, rows %d, want 2", err, settings(t, db))
	}
}

func TestWithinTxRollsBackOnError(t *testing.T) {
	db, tx := openTx(t)
	boom := errors.New("boom")
	err := tx.WithinTx(context.Background(), func(ctx context.Context) error {
		if err := setting(ctx, db, "a"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || settings(t, db) != 0 {
		t.Fatalf("err %v, rows %d, want boom and 0", err, settings(t, db))
	}
}

// A nested WithinTx joins the outer transaction: the outer error rolls back both writes.
func TestWithinTxNestedReusesOuter(t *testing.T) {
	db, tx := openTx(t)
	boom := errors.New("boom")
	err := tx.WithinTx(context.Background(), func(ctx context.Context) error {
		outer := conn(ctx, db).Statement.ConnPool
		if err := tx.WithinTx(ctx, func(inner context.Context) error {
			if conn(inner, db).Statement.ConnPool != outer {
				t.Error("nested call opened another transaction")
			}
			return setting(inner, db, "inner")
		}); err != nil {
			return err
		}
		if err := setting(ctx, db, "outer"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || settings(t, db) != 0 {
		t.Fatalf("err %v, rows %d, want boom and 0", err, settings(t, db))
	}
}

// With a single pooled connection, a read and a write through conn inside a transaction
// must not wait for a second connection.
func TestWithinTxReadAndWriteDoNotDeadlock(t *testing.T) {
	db, tx := openTx(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := tx.WithinTx(ctx, func(ctx context.Context) error {
		var n int64
		if err := conn(ctx, db).Model(&storage.ApplicationSetting{}).Count(&n).Error; err != nil {
			return err
		}
		return setting(ctx, db, "a")
	})
	if err != nil {
		t.Fatalf("read+write inside a transaction: %v", err)
	}
}

// Outside a transaction conn uses the root handle, bound to ctx.
func TestConnOutsideTx(t *testing.T) {
	db, _ := openTx(t)
	if err := setting(context.Background(), db, "a"); err != nil || settings(t, db) != 1 {
		t.Fatalf("err %v, rows %d", err, settings(t, db))
	}
}

func TestWithinTxRollsBackOnPanic(t *testing.T) {
	db, tx := openTx(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic was swallowed")
			}
		}()
		tx.WithinTx(context.Background(), func(ctx context.Context) error {
			if err := setting(ctx, db, "a"); err != nil {
				return err
			}
			panic("boom")
		})
	}()
	if n := settings(t, db); n != 0 {
		t.Fatalf("rows %d after panic, want 0", n)
	}
}

// A ctx cancelled inside fn makes the transaction fail and roll back.
func TestWithinTxRollsBackOnCancel(t *testing.T) {
	db, tx := openTx(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := setting(ctx, db, "a"); err != nil {
			return err
		}
		cancel()
		return setting(ctx, db, "b")
	})
	if err == nil || settings(t, db) != 0 {
		t.Fatalf("err %v, rows %d, want an error and 0", err, settings(t, db))
	}
}

// conn honours ctx outside a transaction too.
func TestConnOutsideTxHonoursCtx(t *testing.T) {
	db, _ := openTx(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := setting(ctx, db, "a"); err == nil {
		t.Fatal("write with a cancelled ctx succeeded")
	}
}

// AfterCommit work runs once the outermost transaction commits, in order, and never on
// rollback; outside a transaction it runs at once.
func TestAfterCommit(t *testing.T) {
	_, tx := openTx(t)
	var ran []string
	err := tx.WithinTx(context.Background(), func(ctx context.Context) error {
		tx.AfterCommit(ctx, func() { ran = append(ran, "a") })
		if err := tx.WithinTx(ctx, func(inner context.Context) error {
			tx.AfterCommit(inner, func() { ran = append(ran, "b") })
			return nil
		}); err != nil {
			return err
		}
		if len(ran) != 0 {
			t.Error("after-commit work ran before the commit")
		}
		return nil
	})
	if err != nil || len(ran) != 2 || ran[0] != "a" || ran[1] != "b" {
		t.Fatalf("err %v, ran %v, want [a b]", err, ran)
	}

	ran = nil
	tx.WithinTx(context.Background(), func(ctx context.Context) error {
		tx.AfterCommit(ctx, func() { ran = append(ran, "x") })
		return errors.New("boom")
	})
	if len(ran) != 0 {
		t.Fatalf("after-commit work ran on rollback: %v", ran)
	}

	tx.AfterCommit(context.Background(), func() { ran = append(ran, "now") })
	if len(ran) != 1 {
		t.Fatal("after-commit work outside a transaction did not run at once")
	}
}

// After-commit work may use the database: the connection is free again.
func TestAfterCommitCanUseTheDatabase(t *testing.T) {
	db, tx := openTx(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var after error
	err := tx.WithinTx(ctx, func(txCtx context.Context) error {
		tx.AfterCommit(txCtx, func() { after = setting(ctx, db, "after") })
		return setting(txCtx, db, "in")
	})
	if err != nil || after != nil || settings(t, db) != 2 {
		t.Fatalf("err %v, after %v, rows %d", err, after, settings(t, db))
	}
}
