package sqlite

import (
	"path/filepath"
	"testing"
	"time"

	"personal-ai-workspace/internal/storage"
)

func TestMigrateIsIdempotentAndBackupRestores(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data", "workspace.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if SchemaVersion(db) < 1 {
		t.Fatal("no schema version recorded")
	}
	var mode string
	db.Raw("PRAGMA journal_mode").Scan(&mode)
	if mode != "wal" {
		t.Fatalf("journal_mode = %s, want wal", mode)
	}
	now := time.Now().UTC()
	db.Create(&storage.Task{ID: "t1", Title: "kept", Provider: "claude", Category: "coding", Status: storage.StatusCreated, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	backup := filepath.Join(dir, "backup.db")
	if err := Backup(db, backup); err != nil {
		t.Fatal(err)
	}
	if err := Backup(db, backup); err == nil {
		t.Fatal("backup must not overwrite an existing file")
	}
	db.Create(&storage.Task{ID: "t2", Title: "after backup", Provider: "claude", Category: "coding", Status: storage.StatusCreated, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	if c, err := db.DB(); err == nil {
		c.Close()
	}
	if err := Restore(backup, path); err != nil {
		t.Fatal(err)
	}
	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	db2.Model(&storage.Task{}).Count(&n)
	if n != 1 {
		t.Fatalf("restored database has %d tasks, want 1", n)
	}
}
