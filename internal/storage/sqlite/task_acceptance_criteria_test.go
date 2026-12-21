package sqlite

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestTaskRepoKeepsAcceptanceCriteria(t *testing.T) {
	db, _ := openTx(t)
	repo := NewTaskRepo(db)
	want := []string{`Quote " and <b>tag</b> kept`, "Second, with a comma"}
	insertTask(t, repo, "c1", domain.StatusCreated, 0, func(tk *domain.Task) { tk.AcceptanceCriteria = want })
	insertTask(t, repo, "c2", domain.StatusCreated, 0)
	got, err := repo.Get(context.Background(), "c1")
	if err != nil || !slices.Equal(got.AcceptanceCriteria, want) {
		t.Fatalf("round trip: %q, %v", got.AcceptanceCriteria, err)
	}
	// Listing reads them too, and a task without criteria reads as none.
	list, err := repo.ByIDs(context.Background(), []string{"c1", "c2"})
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %v %v", list, err)
	}
	for _, tk := range list {
		if tk.ID == "c1" && !slices.Equal(tk.AcceptanceCriteria, want) || tk.ID == "c2" && tk.AcceptanceCriteria != nil {
			t.Errorf("%s listed with criteria %q", tk.ID, tk.AcceptanceCriteria)
		}
	}
}

// TestTaskAcceptanceCriteriaMigrationKeepsOldRows applies the column to a database created
// before it: existing tasks read as having no criteria.
func TestTaskAcceptanceCriteriaMigrationKeepsOldRows(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE tasks DROP COLUMN acceptance_criteria`, `DELETE FROM schema_migrations WHERE version = 10`} {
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
	if err != nil || got.AcceptanceCriteria != nil || got.Title != "Old" {
		t.Fatalf("old task after migration: %+v %v", got, err)
	}
}
