package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

var _ workspace.RepositoryStore = (*RepositoryRepo)(nil)

func TestRepositoryRepo(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	r := NewRepositoryRepo(db)
	at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	for _, x := range []domain.Repository{
		{ID: "id-b", Name: "zeta", Path: "/r/zeta", DefaultBranch: "main", CreatedAt: at},
		{ID: "id-a", Name: "alpha", Path: "/r/alpha", DefaultBranch: "trunk", CreatedAt: at},
	} {
		if err := r.Insert(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	for _, dup := range []domain.Repository{
		{ID: "id-c", Name: "alpha", Path: "/r/other", CreatedAt: at},
		{ID: "id-d", Name: "other", Path: "/r/zeta", CreatedAt: at},
	} {
		if err := r.Insert(ctx, dup); !errors.Is(err, workspace.ErrRepositoryExists) {
			t.Errorf("duplicate %+v: %v, want ErrRepositoryExists", dup, err)
		}
	}
	list, err := r.List(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "zeta" {
		t.Fatalf("List = %+v, %v; want sorted by name", list, err)
	}
	if got, ok, err := r.Find(ctx, "id-b"); !ok || err != nil || got.Name != "zeta" || !got.CreatedAt.Equal(at) {
		t.Errorf("Find by id = %+v %v %v", got, ok, err)
	}
	if got, ok, _ := r.Find(ctx, "alpha"); !ok || got.DefaultBranch != "trunk" {
		t.Errorf("Find by name = %+v %v", got, ok)
	}
	if _, ok, err := r.Find(ctx, "nope"); ok || err != nil {
		t.Errorf("Find missing: ok=%v err=%v", ok, err)
	}
}
