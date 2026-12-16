package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

var _ command.HistoryRepository = (*CommandHistoryRepo)(nil)

// Executed commands land in command_history and come back newest first.
func TestCommandHistoryRepo(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	r := command.NewRegistry(NewCommandHistoryRepo(db), nil, nil, domain.SystemClock)
	r.Register(command.Command{Name: "usage", Permission: command.PermRead,
		Handler: func(context.Context, command.Context) (command.Result, error) { return command.Result{Text: "ok"}, nil }})
	for _, input := range []string{"first", "second", "third"} {
		if _, err := r.Execute(ctx, command.ExecuteRequest{Command: "usage", Input: input}, "t"); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.History(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Input != "third" || got[1].Input != "second" {
		t.Fatalf("History(2) = %+v, %v", got, err)
	}
	if h := got[0]; h.Command != "usage" || h.Status != "ok" || h.Result != "ok" || h.Args != "{}" || time.Since(h.CreatedAt) > time.Minute {
		t.Errorf("entry = %+v", h)
	}
}
