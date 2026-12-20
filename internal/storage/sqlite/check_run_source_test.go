package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// TestCheckRunSourceMigrationKeepsOldRows applies the source column to a database created
// before it: runs stored then are the agent's. New rows keep their source.
func TestCheckRunSourceMigrationKeepsOldRows(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE check_runs DROP COLUMN source`, `DELETE FROM schema_migrations WHERE version = 11`} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := db.Exec(`INSERT INTO check_runs (id, task_id, provider, ref, kind, check_text, result, observed_at, created_at)
		VALUES ('old', 't', 'claude', 'tool-1', 'test', 'go test ./...', 'pass', ?, ?)`, at, at).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	repo := NewCheckRunRepo(db)
	for _, r := range []domain.CheckRun{
		{ID: "hostd", TaskID: "t", Source: domain.CheckSourceHostd, Provider: "hostd", Ref: "hostd:1", Kind: "test", CheckText: "make test",
			Result: domain.CheckFail, ObservedAt: at, CreatedAt: at.Add(2 * time.Second)},
		{ID: "unset", TaskID: "t", Provider: "codex", Ref: "item-1", Kind: "test", CheckText: "make test",
			Result: domain.CheckPass, ObservedAt: at, CreatedAt: at.Add(time.Second)},
	} {
		if _, err := repo.InsertNew(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := repo.Recent(ctx, "t", 10)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.ID] = r.Source
	}
	if len(got) != 3 || got["old"] != "agent" || got["unset"] != "agent" || got["hostd"] != "hostd" {
		t.Fatalf("sources %v", got)
	}
}
