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

// TestNotificationDetailMigrationKeepsOldRows applies the detail column to a database
// created before it existed: existing notifications get an empty detail.
func TestNotificationDetailMigrationKeepsOldRows(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	// Roll the schema back to before the detail column.
	for _, q := range []string{`ALTER TABLE notifications DROP COLUMN detail`, `DELETE FROM schema_migrations WHERE version >= 3`} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`INSERT INTO notifications (id, event_seq, event_id, type, source, severity, task_id, session_id, approval_id, message, actions, created_at)
		VALUES ('n1', 1, 'e1', 'agent.waiting_for_input', 'claude', 'info', 't1', 's1', '', 'old', '[]', ?)`, time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	var n storage.Notification
	if err := db.First(&n, "id = ?", "n1").Error; err != nil {
		t.Fatal(err)
	}
	if n.Detail != "" || n.Message != "old" {
		t.Fatalf("old row after migration: detail=%q message=%q", n.Detail, n.Message)
	}
}
