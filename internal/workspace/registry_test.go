package workspace_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"

	"github.com/vietnguyen87/v-agents/internal/gitexec"
)

// memStore is an in-memory workspace.RepositoryStore that refuses a taken name or path.
type memStore struct {
	rows []domain.Repository
	err  error
}

func (m *memStore) Insert(_ context.Context, r domain.Repository) error {
	if m.err != nil {
		return m.err
	}
	for _, x := range m.rows {
		if x.Name == r.Name || x.Path == r.Path {
			return workspace.ErrRepositoryExists
		}
	}
	m.rows = append(m.rows, r)
	return nil
}

func (m *memStore) List(context.Context) ([]domain.Repository, error) { return m.rows, m.err }

func (m *memStore) Find(_ context.Context, idOrName string) (domain.Repository, bool, error) {
	for _, x := range m.rows {
		if x.ID == idOrName || x.Name == idOrName {
			return x, true, m.err
		}
	}
	return domain.Repository{}, false, m.err
}

func TestAddRepositoryRules(t *testing.T) {
	ctx := context.Background()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "api-server")
	plain := filepath.Join(root, "plain")
	os.MkdirAll(repo, 0o700)
	os.MkdirAll(plain, 0o700)
	run(t, repo, "init", "-q", "-b", "trunk")
	run(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	store := &memStore{}
	m := workspace.NewManager(store, security.NewPathGuard([]string{root}), gitexec.New(), filepath.Join(root, "wt"))

	rec, err := m.AddRepository(ctx, "", repo)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Name != "api-server" || rec.Path != repo || rec.DefaultBranch != "trunk" || rec.ID == "" || rec.CreatedAt.IsZero() {
		t.Fatalf("registered %+v: want the folder name, real path and current branch", rec)
	}
	if len(store.rows) != 1 || store.rows[0] != rec {
		t.Fatalf("stored %+v", store.rows)
	}
	if _, err := m.AddRepository(ctx, "other", repo); !errors.Is(err, workspace.ErrRepositoryExists) {
		t.Errorf("same path again: %v, want workspace.ErrRepositoryExists", err)
	}
	if _, err := m.AddRepository(ctx, "bad name!", repo); err == nil {
		t.Error("invalid name accepted")
	}
	if _, err := m.AddRepository(ctx, "plain", plain); err == nil {
		t.Error("folder that is not a git repository accepted")
	}
	if _, err := m.AddRepository(ctx, "x", t.TempDir()); err == nil {
		t.Error("path outside the allowed roots accepted")
	}
	if len(store.rows) != 1 {
		t.Fatalf("refused repositories were stored: %+v", store.rows)
	}
}

func TestFindRepository(t *testing.T) {
	ctx := context.Background()
	store := &memStore{rows: []domain.Repository{{ID: "id-1", Name: "app"}}}
	m := workspace.NewManager(store, security.NewPathGuard(nil), gitexec.New(), "")
	for _, key := range []string{"id-1", "app"} {
		if r, err := m.FindRepository(ctx, key); err != nil || r.ID != "id-1" {
			t.Errorf("FindRepository(%q) = %+v, %v", key, r, err)
		}
	}
	if _, err := m.FindRepository(ctx, "nope"); err == nil || err.Error() != `repository "nope" is not registered` {
		t.Errorf("missing: %v", err)
	}
	store.err = errors.New("db down")
	if _, err := m.FindRepository(ctx, "app"); err == nil || err.Error() != `repository "app" is not registered` {
		t.Errorf("store error: %v", err)
	}
	if list, err := m.ListRepositories(ctx); err == nil || len(list) != 1 {
		t.Errorf("ListRepositories must pass the store's result through: %v %v", list, err)
	}
}
