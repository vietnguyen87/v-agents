package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

var (
	_ usage.Repository = (*UsageRepo)(nil)
	_ usage.LimitStore = (*LimitRepo)(nil)
)

// A session's newer numbers replace its row (they are cumulative), keeping created_at;
// another session of the same task gets its own row.
func TestUsageRepoUpsertLatest(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	tr := usage.NewTracker(NewUsageRepo(db), nil, func() time.Time { return now })
	c := 0.5
	if err := tr.Record(ctx, "t1", "claude", "s1", &agent.Usage{InputTokens: 10, Source: "hook"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := tr.Record(ctx, "t1", "claude", "s1", &agent.Usage{InputTokens: 30, OutputTokens: 4, CostUSD: &c, Source: "transcript"}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Record(ctx, "t1", "claude", "s2", &agent.Usage{InputTokens: 1, Source: "hook"}); err != nil {
		t.Fatal(err)
	}
	rows, err := tr.ForTask(ctx, "t1")
	if err != nil || len(rows) != 2 {
		t.Fatalf("ForTask = %+v, %v; want 2 rows", rows, err)
	}
	r := rows[0]
	if r.InputTokens != 30 || r.OutputTokens != 4 || r.CostUSD == nil || *r.CostUSD != 0.5 || r.Source != "transcript" {
		t.Errorf("replaced row = %+v", r)
	}
	if !r.CreatedAt.Equal(now.Add(-time.Minute)) || !r.UpdatedAt.Equal(now) {
		t.Errorf("created %v updated %v: created_at must stay, updated_at must move", r.CreatedAt, r.UpdatedAt)
	}
}

// One session holds one row per model; replacing the session removes every model row it
// had, other sessions untouched.
func TestUsageRepoReplaceSessionPerModel(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewUsageRepo(db)
	at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	row := func(sess, model string, out int64) domain.AgentUsage {
		return domain.AgentUsage{TaskID: "t", Provider: "claude", SessionID: sess, Model: model, OutputTokens: out, Source: "x", CreatedAt: at, UpdatedAt: at}
	}
	if err := repo.ReplaceSession(ctx, "t", "s1", []domain.AgentUsage{row("s1", "opus", 1), row("s1", "sonnet", 2)}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceSession(ctx, "t", "s2", []domain.AgentUsage{row("s2", "opus", 9)}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceSession(ctx, "t", "s1", []domain.AgentUsage{row("s1", "opus", 5)}); err != nil {
		t.Fatal(err)
	}
	rows, _ := repo.ForTask(ctx, "t")
	got := map[string]int64{}
	for _, r := range rows {
		got[r.SessionID+"/"+r.Model] = r.OutputTokens
	}
	if len(got) != 2 || got["s1/opus"] != 5 || got["s2/opus"] != 9 {
		t.Fatalf("rows = %v, want s1/opus=5 and s2/opus=9", got)
	}
}

// UpdatedSince filters on updated_at, whatever the zone of since (rows are stored in
// UTC); the zero time returns every row.
func TestUsageRepoUpdatedSince(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewUsageRepo(db)
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	recent := old.Add(48 * time.Hour)
	for i, at := range []time.Time{old, recent} {
		id := string(rune('a' + i))
		u := domain.AgentUsage{TaskID: id, Provider: "claude", Source: "hook", CreatedAt: at, UpdatedAt: at}
		if err := repo.ReplaceSession(ctx, id, "", []domain.AgentUsage{u}); err != nil {
			t.Fatal(err)
		}
	}
	if all, _ := repo.UpdatedSince(ctx, time.Time{}); len(all) != 2 || all[0].TaskID != "a" {
		t.Fatalf("all rows = %+v", all)
	}
	if got, _ := repo.UpdatedSince(ctx, old.Add(time.Hour)); len(got) != 1 || got[0].TaskID != "b" {
		t.Fatalf("rows since = %+v, want only b", got)
	}
	plus7 := time.FixedZone("+07", 7*3600)
	if got, _ := repo.UpdatedSince(ctx, recent.Add(-time.Hour).In(plus7)); len(got) != 1 || got[0].TaskID != "b" {
		t.Fatalf("rows since (+07) = %+v, want only b", got)
	}
	if got, _ := repo.UpdatedSince(ctx, recent.Add(time.Hour).In(plus7)); len(got) != 0 {
		t.Fatalf("rows since (+07, after both) = %+v, want none", got)
	}
}

// WithoutModel lists rows with no model and no cost whose session has a provider session
// id, with that id.
func TestUsageRepoWithoutModel(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewUsageRepo(db)
	at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	sessions := NewAgentSessionRepo(db)
	for id, psid := range map[string]string{"s1": "p1", "s2": "p2", "s3": "p3", "s4": ""} {
		if err := sessions.Insert(ctx, domain.AgentSession{ID: id, TaskID: "t", Provider: "claude", TmuxSession: "pa-" + id,
			ProviderSessionID: psid, State: domain.SessionActive, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	c := 1.0
	for _, u := range []domain.AgentUsage{
		{SessionID: "s1", OutputTokens: 7},
		{SessionID: "s2", Model: "opus", OutputTokens: 1},
		{SessionID: "s3", CostUSD: &c},
		{SessionID: "s4", OutputTokens: 2},
		{SessionID: "gone", OutputTokens: 3},
	} {
		u.TaskID, u.Provider, u.Source, u.CreatedAt, u.UpdatedAt = "t", "claude", "x", at, at.Add(time.Minute)
		if err := repo.ReplaceSession(ctx, "t", u.SessionID, []domain.AgentUsage{u}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repo.WithoutModel(ctx)
	if err != nil || len(got) != 1 {
		t.Fatalf("WithoutModel = %+v, %v; want only s1", got, err)
	}
	if p := got[0]; p.SessionID != "s1" || p.ProviderSessionID != "p1" || p.OutputTokens != 7 || !p.UpdatedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("pending = %+v", p)
	}
}

// TaskTitles includes archived tasks; ActiveTasks counts running and waiting tasks per
// provider.
func TestUsageRepoTaskTitlesAndActiveTasks(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	tasks := NewTaskRepo(db)
	insertTask(t, tasks, "r1", domain.StatusRunning, 0)
	insertTask(t, tasks, "r2", domain.StatusWaitingForApproval, 0)
	insertTask(t, tasks, "x1", domain.StatusWaitingForInput, 0, func(tk *domain.Task) { tk.Provider = "codex" })
	insertTask(t, tasks, "q1", domain.StatusQueued, 0)
	insertTask(t, tasks, "d1", domain.StatusCompleted, 0, func(tk *domain.Task) { tk.Archived = true })
	repo := NewUsageRepo(db)
	titles, err := repo.TaskTitles(ctx, []string{"r1", "d1", "missing"})
	if err != nil || len(titles) != 2 || titles["r1"] != "T r1" || titles["d1"] != "T d1" {
		t.Fatalf("titles = %v, %v", titles, err)
	}
	active, err := repo.ActiveTasks(ctx)
	if err != nil || len(active) != 2 || active["claude"] != 2 || active["codex"] != 1 {
		t.Fatalf("active = %v, %v; want claude 2, codex 1", active, err)
	}
}

// The model migration rebuilds agent_usage: rows stored before it keep their numbers with
// no model, and a session may then hold one row per model.
func TestUsageModelMigrationKeepsOldRows(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE agent_usage`,
		`CREATE TABLE agent_usage (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, provider TEXT NOT NULL,
			session_id TEXT NOT NULL DEFAULT '', input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_creation_tokens INTEGER NOT NULL DEFAULT 0, cost_usd REAL,
			source TEXT NOT NULL, created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL, UNIQUE(task_id, session_id))`,
		`DELETE FROM schema_migrations WHERE version >= 12`, // later migrations run again on the rebuilt table
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := db.Exec(`INSERT INTO agent_usage (task_id, provider, session_id, input_tokens, output_tokens, cost_usd, source, created_at, updated_at)
		VALUES ('t', 'claude', 's1', 10, 20, 0.5, 'old', ?, ?)`, at, at).Error; err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	repo := NewUsageRepo(db)
	rows, err := repo.ForTask(ctx, "t")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	if r := rows[0]; r.Model != "" || r.InputTokens != 10 || r.OutputTokens != 20 || r.CostUSD == nil || *r.CostUSD != 0.5 ||
		r.Source != "old" || !r.UpdatedAt.Equal(at) {
		t.Fatalf("old row = %+v", r)
	}
	two := []domain.AgentUsage{
		{TaskID: "t", Provider: "claude", SessionID: "s2", Model: "opus", Source: "x", CreatedAt: at, UpdatedAt: at},
		{TaskID: "t", Provider: "claude", SessionID: "s2", Model: "sonnet", Source: "x", CreatedAt: at, UpdatedAt: at},
	}
	if err := repo.ReplaceSession(ctx, "t", "s2", two); err != nil {
		t.Fatalf("two models in one session: %v", err)
	}
	if err := db.Exec(`INSERT INTO agent_usage (task_id, provider, session_id, model, source, created_at, updated_at)
		VALUES ('t', 'claude', 's2', 'opus', 'x', ?, ?)`, at, at).Error; err == nil {
		t.Fatal("a second row for the same session and model was accepted")
	}
}

// A resumed session reads the same cumulative transcript as the session before it, so its
// rows replace that session's rows (same task and source file). Rows of other files, of
// headless runs (no source file) and of other tasks stay.
func TestUsageRepoReplaceSessionSameSourceFile(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewUsageRepo(db)
	at := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	row := func(task, sess, model, file string, out int64, when time.Time) domain.AgentUsage {
		return domain.AgentUsage{TaskID: task, Provider: "claude", SessionID: sess, Model: model, SourceFile: file,
			OutputTokens: out, Source: "x", CreatedAt: when, UpdatedAt: when}
	}
	for _, rs := range [][]domain.AgentUsage{
		{row("t", "s1", "opus", "a.jsonl", 5, at), row("t", "s1", "sonnet", "a.jsonl", 1, at)},
		{row("t", "s2", "opus", "b.jsonl", 2, at)},
		{row("t", "s3", "", "", 3, at)},
		{row("u", "s9", "opus", "a.jsonl", 7, at)},
	} {
		if err := repo.ReplaceSession(ctx, rs[0].TaskID, rs[0].SessionID, rs); err != nil {
			t.Fatal(err)
		}
	}
	later := at.Add(24 * time.Hour)
	if err := repo.ReplaceSession(ctx, "t", "s4", []domain.AgentUsage{row("t", "s4", "opus", "a.jsonl", 9, later)}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceSession(ctx, "t", "s5", []domain.AgentUsage{row("t", "s5", "", "", 4, later)}); err != nil {
		t.Fatal(err)
	}
	rows, _ := repo.ForTask(ctx, "t")
	got := map[string]int64{}
	for _, r := range rows {
		got[r.SessionID+"/"+r.Model] = r.OutputTokens
		if r.SessionID == "s4" && !r.CreatedAt.Equal(at) {
			t.Errorf("s4 created %v, want the replaced session's %v", r.CreatedAt, at)
		}
	}
	want := map[string]int64{"s2/opus": 2, "s3/": 3, "s4/opus": 9, "s5/": 4}
	if len(got) != len(want) {
		t.Fatalf("rows = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("rows = %v, want %v", got, want)
		}
	}
	if other, _ := repo.ForTask(ctx, "u"); len(other) != 1 || other[0].OutputTokens != 7 {
		t.Fatalf("other task = %+v, want untouched", other)
	}
}

// The source-file migration names the transcript of every Claude transcript row (its
// provider session id) and keeps only the newest session per task and transcript: a resumed
// session's numbers already include the session before it. Headless rows keep no file.
func TestUsageSourceFileMigrationDropsResumedDuplicates(t *testing.T) {
	ctx := context.Background()
	db, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`ALTER TABLE agent_usage DROP COLUMN source_file`, `DELETE FROM schema_migrations WHERE version = 13`} {
		if err := db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 5, 14, 0, 0, 0, time.UTC)
	sessions := NewAgentSessionRepo(db)
	for id, psid := range map[string]string{"s1": "p", "s2": "p", "s3": "q", "s4": "p"} {
		if err := sessions.Insert(ctx, domain.AgentSession{ID: id, TaskID: "t", Provider: "claude", TmuxSession: "pa-" + id,
			ProviderSessionID: psid, State: domain.SessionEnded, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct {
		sess, model, source string
		out                 int64
		updated             time.Time
	}{
		{"s1", "opus", "claude transcript", 5, at},
		{"s1", "sonnet", "claude transcript", 1, at},
		{"s2", "opus", "claude transcript", 9, at.Add(17 * time.Hour)},
		{"s3", "opus", "claude transcript", 2, at},
		{"s4", "", "claude stream-json result", 4, at.Add(time.Hour)},
	} {
		if err := db.Exec(`INSERT INTO agent_usage (task_id, provider, session_id, model, output_tokens, source, created_at, updated_at)
			VALUES ('t', 'claude', ?, ?, ?, ?, ?, ?)`, r.sess, r.model, r.out, r.source, at, r.updated).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	rows, _ := NewUsageRepo(db).ForTask(ctx, "t")
	got := map[string]string{}
	for _, r := range rows {
		got[r.SessionID+"/"+r.Model] = r.SourceFile
	}
	want := map[string]string{"s2/opus": "p.jsonl", "s3/opus": "q.jsonl", "s4/": ""}
	if len(got) != len(want) || got["s2/opus"] != want["s2/opus"] || got["s3/opus"] != want["s3/opus"] || got["s4/"] != "" {
		t.Fatalf("rows (session/model → source file) = %v, want %v", got, want)
	}
}
