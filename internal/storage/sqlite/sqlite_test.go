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
	for _, q := range []string{`ALTER TABLE notifications DROP COLUMN detail`, `DELETE FROM schema_migrations WHERE version = 3`} {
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

// TestPushSubscriptionsMigrationUpgradesAndCascades applies the push table to a database
// at version 4 with an existing token: the table appears, enforces its token reference
// and follows a token's deletion.
func TestPushSubscriptionsMigrationUpgradesAndCascades(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE push_subscriptions`, `DELETE FROM schema_migrations WHERE version = 5`} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	if err := db.Create(&storage.ClientToken{ID: "tok", Name: "phone", TokenHash: "h", CreatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	if SchemaVersion(db) < 5 {
		t.Fatalf("schema version %d after upgrade", SchemaVersion(db))
	}
	row := storage.PushSubscription{ID: "s1", TokenID: "tok", Endpoint: "https://web.push.apple.com/x", P256dh: "p", Auth: "a", KeyHash: "k", CreatedAt: now}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	orphan := row
	orphan.ID, orphan.TokenID, orphan.Endpoint = "s2", "unknown", "https://web.push.apple.com/y"
	if db.Create(&orphan).Error == nil {
		t.Fatal("subscription for an unknown token was stored")
	}
	if err := db.Exec(`DELETE FROM client_tokens WHERE id = 'tok'`).Error; err != nil {
		t.Fatal(err)
	}
	var n int64
	db.Model(&storage.PushSubscription{}).Count(&n)
	if n != 0 {
		t.Fatal("subscription survived its token's deletion")
	}
}
