package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestTaskRepoKeepsModelAndEffort(t *testing.T) {
	db, _ := openTx(t)
	repo := NewTaskRepo(db)
	insertTask(t, repo, "m1", domain.StatusCreated, 0, func(tk *domain.Task) { tk.Model, tk.Effort = `my"model;x`, "high" })
	got, err := repo.Get(context.Background(), "m1")
	if err != nil || got.Model != `my"model;x` || got.Effort != "high" {
		t.Fatalf("round trip: model %q effort %q, %v", got.Model, got.Effort, err)
	}
}

// TestTaskModelEffortMigrationKeepsOldRows applies the model and effort columns to a
// database created before them: existing tasks get empty values (the agent's defaults).
func TestTaskModelEffortMigrationKeepsOldRows(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE tasks DROP COLUMN model`, `ALTER TABLE tasks DROP COLUMN effort`,
		`DELETE FROM schema_migrations WHERE version = 9`} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Exec(`INSERT INTO tasks (id, title, description, repository_id, repo_path, working_dir, branch, worktree_path,
		provider, category, mode, isolation, status, status_reason, session_id, provider_session_id, hook_token_hash,
		archived, created_at, updated_at, last_activity_at)
		VALUES ('old', 'Old', '', '', '/r', '/r', '', '', 'claude', 'coding', 'interactive', 'auto', 'COMPLETED', '', '', '', '',
		0, ?, ?, ?)`, taskAt, taskAt, taskAt).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	got, err := NewTaskRepo(db).Get(context.Background(), "old")
	if err != nil || got.Model != "" || got.Effort != "" || got.Title != "Old" {
		t.Fatalf("old task after migration: %+v %v", got, err)
	}
}
