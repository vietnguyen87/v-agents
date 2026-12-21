package api

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/session"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/sysmetrics"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// The golden tests lock the JSON the phone app reads: field names, value types, nesting
// and status codes, error statuses included. Run `go test ./internal/api -run Golden
// -update` to accept an intended contract change, then review the diff of
// testdata/golden. During a refactor, a golden file that changes is a regression.
var updateGolden = flag.Bool("update", false, "rewrite testdata/golden from the current responses")

// goldenT0 is the base time of every seeded row, so stored timestamps are fixed.
var goldenT0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// goldenFarFuture keeps seeded pending approvals open whatever the real clock says.
var goldenFarFuture = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)

func goldenAt(min int) time.Time { return goldenT0.Add(time.Duration(min) * time.Minute) }

func goldenPtr[T any](v T) *T { return &v }

type goldenServer struct {
	h         http.Handler
	token     string
	approvals *approval.Manager
	db        *gorm.DB // for case setups that need extra rows
}

// newGoldenServer wires the real modules on an empty database, seeds fixed rows and
// returns the full router. Only this setup changes when module constructors change;
// the golden files must not.
func newGoldenServer(t *testing.T) goldenServer {
	t.Helper()
	return newGoldenServerTmux(t, "#!/bin/sh\necho \"can't find session\" >&2\nexit 1\n")
}

// newGoldenServerTmux is newGoldenServer with a chosen tmux stand-in script.
func newGoldenServerTmux(t *testing.T, tmuxScript string) goldenServer {
	t.Helper()
	return newGoldenServerConfig(t, tmuxScript, true)
}

// newGoldenServerConfig is newGoldenServerTmux with terminal.web_input_enabled chosen.
func newGoldenServerConfig(t *testing.T, tmuxScript string, webInput bool) goldenServer {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(filepath.Join(dir, "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// A tmux stand-in that knows no session: live session fields stay deterministic.
	fakeTmux := filepath.Join(dir, "tmux")
	if err := os.WriteFile(fakeTmux, []byte(tmuxScript), 0o755); err != nil {
		t.Fatal(err)
	}
	tmux := &session.Tmux{Path: fakeTmux, Socket: "golden"}

	bus := testBus(db, log)
	inbox := testInbox(db, log)
	approvals := testApprovals(db)
	use := usage.NewTracker(sqlite.NewUsageRepo(db), sqlite.NewLimitRepo(db), domain.SystemClock)
	audit := security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log)
	tokens := security.NewTokenStore(sqlite.NewTokenRepo(db), domain.SystemClock, 5, time.Minute)
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{"/golden/repos"}), gitexec.New(), "/golden/worktrees")
	monitor := resource.NewMonitor(sqlite.NewMetricRepo(db), sysmetrics.Sampler{}, bus, domain.SystemClock, log, dir, resource.Thresholds{CPU: 90, Memory: 85, Disk: 95},
		time.Minute, time.Minute, time.Hour)
	tasks := testTasks(db, log, task.Options{
		MaxConcurrent: 3, SessionPrefix: "golden", DefaultBaseRef: "main", DefaultIsolation: "worktree",
		RepoIsolation: map[string]string{"app": "none"},
	}, func(d *task.Deps) {
		d.Runner, d.Workspace, d.Approvals, d.Usage, d.Audit, d.Inbox, d.Events = tmux, ws, approvals, use, audit, inbox, bus
	})
	commands := command.NewRegistry(sqlite.NewCommandHistoryRepo(db), bus, audit, domain.SystemClock)
	command.RegisterBuiltins(commands, command.Deps{Tasks: tasks, Usage: use, Monitor: monitor, Workspace: ws})

	secret := security.NewSecret(security.TokenPrefix)
	seed(t, db, domain.ClientToken{ID: "0000c11e-0000-4000-8000-000000000001", Name: "golden",
		TokenHash: security.HashSecret(secret), CreatedAt: goldenT0})
	seedGolden(t, db, inbox)

	var cfg config.Config
	cfg.Terminal.WebInputEnabled = webInput
	h := NewRouter(Deps{Config: cfg, Log: log, Tokens: tokens, Audit: audit, Bus: bus, Inbox: inbox, Approvals: approvals,
		Tasks: tasks, Providers: agent.NewRegistry(), Workspace: ws, Monitor: monitor, Usage: use,
		Commands: commands, Tmux: tmux, Version: "golden", StartedAt: goldenT0})
	return goldenServer{h: h, token: secret, approvals: approvals, db: db}
}

// seedGolden stores rows of every kind the read endpoints return. Times are chosen so
// that a list sorted by the wrong column comes out in a different order: tasks
// (last_activity_at vs created_at), sessions (created_at vs updated_at), approvals
// (created_at vs id) and notifications (event_seq vs created_at).
func seedGolden(t *testing.T, db *gorm.DB, inbox *notification.Inbox) {
	t.Helper()
	at, ptr := goldenAt, goldenPtr[time.Time]
	seed(t, db, domain.Repository{ID: "repo-1", Name: "app", Path: "/golden/repos/app", DefaultBranch: "main", CreatedAt: at(0)})

	seed(t, db, domain.Task{ID: "task-wait", Title: "Fix the login test", Description: "make go test pass",
		RepositoryID: "repo-1", RepoPath: "/golden/repos/app", WorkingDir: "/golden/worktrees/task-wait",
		Branch: "agent/task-wait", WorktreePath: "/golden/worktrees/task-wait", BaseCommit: "abc123", BaseRef: "main",
		Provider: "claude", Category: "coding", Mode: agent.ModeInteractive, Isolation: "worktree",
		Status: domain.StatusWaitingForInput, StatusReason: "agent asked a question", Progress: goldenPtr(0.5),
		SessionID: "sess-wait", ProviderSessionID: "prov-wait", HookTokenHash: "secret-hash",
		CreatedAt: at(1), UpdatedAt: at(12), StartedAt: ptr(at(2)), LastActivityAt: at(12)})
	seed(t, db, domain.Task{ID: "task-done", Title: "Bump deps", RepositoryID: "repo-1", RepoPath: "/golden/repos/app",
		WorkingDir: "/golden/gone/task-done", Provider: "codex", Category: "coding", Mode: agent.ModeInteractive,
		Isolation: "none", Status: domain.StatusCompleted, StatusReason: "agent finished", SessionID: "sess-done",
		ExitCode: goldenPtr(0), CreatedAt: at(3), UpdatedAt: at(9), StartedAt: ptr(at(4)), FinishedAt: ptr(at(9)),
		LastActivityAt: at(9)})
	seed(t, db, domain.Task{ID: "task-old", Title: "Old archived task", Provider: "claude", Category: "coding",
		Mode: agent.ModeInteractive, Status: domain.StatusCancelled, Archived: true, WorktreeRemovedAt: ptr(at(-55)),
		CreatedAt: at(-60), UpdatedAt: at(-50), LastActivityAt: at(-50)})

	seed(t, db, domain.AgentSession{ID: "sess-wait", TaskID: "task-wait", Provider: "claude", TmuxSession: "golden-task-wait",
		ProviderSessionID: "prov-wait", WorkingDir: "/golden/worktrees/task-wait", State: domain.SessionActive,
		LogPath: "/golden/logs/sess-wait.log", CreatedAt: at(2), UpdatedAt: at(12)})
	seed(t, db, domain.AgentSession{ID: "sess-done", TaskID: "task-done", Provider: "codex", TmuxSession: "golden-task-done",
		WorkingDir: "/golden/gone/task-done", State: domain.SessionEnded, LogPath: "/golden/logs/sess-done.log",
		CreatedAt: at(4), UpdatedAt: at(9), EndedAt: ptr(at(9))})

	seed(t, db, domain.ApprovalRequest{ID: "appr-1", TaskID: "task-wait", SessionID: "sess-wait", Provider: "claude",
		Action: "Bash", Target: "go test ./...", Reason: "run the tests", RiskLevel: "medium",
		ToolInput: `{"command":"go test ./..."}`, Status: domain.ApprovalPending, CreatedAt: at(5), ExpiresAt: goldenFarFuture})
	seed(t, db, domain.ApprovalRequest{ID: "appr-2", TaskID: "task-done", SessionID: "sess-done", Provider: "codex",
		Action: "Edit", Target: "go.mod", RiskLevel: "low", ToolInput: `{"file_path":"go.mod"}`,
		Status: domain.ApprovalApproved, DecisionNote: "ok", DecidedAt: ptr(at(8)), CreatedAt: at(4), ExpiresAt: at(9)})
	// Still pending in the database but past its deadline: a decision answers 410.
	seed(t, db, domain.ApprovalRequest{ID: "appr-3", TaskID: "task-wait", SessionID: "sess-wait", Provider: "claude",
		Action: "Bash", Target: "rm -rf build", RiskLevel: "high", ToolInput: `{"command":"rm -rf build"}`,
		Status: domain.ApprovalPending, CreatedAt: at(3), ExpiresAt: at(4)})

	events := []domain.Event{
		{Seq: 1, ID: "ev-1", Type: event.TaskCreated, Source: "task-manager", Severity: event.SevInfo, TaskID: "task-wait",
			Message: "Task created", Payload: `{"title":"Fix the login test"}`, CreatedAt: at(1)},
		{Seq: 2, ID: "ev-2", Type: event.AgentStarted, Source: "task-manager", Severity: event.SevInfo, TaskID: "task-wait",
			SessionID: "sess-wait", SessionSeq: 1, Message: "Agent started", Payload: `{}`, CreatedAt: at(2)},
		{Seq: 3, ID: "ev-3", Type: event.AgentApproval, Source: "claude", Severity: event.SevWarning, TaskID: "task-wait",
			SessionID: "sess-wait", SessionSeq: 2, Message: "Approval requested: Bash", Payload: `{"approval_id":"appr-1"}`, CreatedAt: at(7)},
		{Seq: 4, ID: "ev-4", Type: event.AgentWaitingInput, Source: "claude", Severity: event.SevWarning, TaskID: "task-wait",
			SessionID: "sess-wait", SessionSeq: 3, Message: "Waiting for input",
			Payload: `{"last_message":"Which test should I fix first?"}`, CreatedAt: at(6)},
		{Seq: 5, ID: "ev-5", Type: event.AgentCompleted, Source: "codex", Severity: event.SevInfo, TaskID: "task-done",
			SessionID: "sess-done", SessionSeq: 1, Message: "Completed", Payload: `{"exit_code":0}`, CreatedAt: at(9)},
		{Seq: 6, ID: "ev-6", Type: event.CheckRecorded, Source: "codex", Severity: event.SevInfo, TaskID: "task-done",
			SessionID: "sess-done", SessionSeq: 2, Message: "build failed",
			Payload: `{"kind":"build","check":"go build ./...","result":"fail","session_id":"sess-done"}`, CreatedAt: at(10)},
	}
	for i := range events {
		seed(t, db, events[i])
		// The real projection writes the Inbox rows, so their actions are the real ones.
		if err := inbox.Project(context.Background(), domain.Event(events[i])); err != nil {
			t.Fatal(err)
		}
	}
	// Inbox rows get random ids from the hook; give them stable ones.
	if err := db.Exec("UPDATE notifications SET id = 'note-' || event_seq").Error; err != nil {
		t.Fatal(err)
	}

	seed(t, db, domain.CheckRun{ID: "run-1", TaskID: "task-done", SessionID: "sess-done", Provider: "codex", Ref: "a",
		Kind: "build", CheckText: "go build ./...", Result: domain.CheckFail, ExitCode: goldenPtr(1), OutputTail: "undefined: foo",
		DurationMs: 4210, RecordedHead: "h", Fingerprint: "f", ObservedAt: at(10), CreatedAt: at(10)})
	seed(t, db, domain.CheckRun{ID: "run-2", TaskID: "task-done", SessionID: "sess-done", Provider: "codex", Ref: "b",
		Kind: "test", CheckText: "go test ./...", Result: domain.CheckPass, ExitCode: goldenPtr(0), DurationMs: 900,
		ObservedAt: at(8), CreatedAt: at(8)})

	seed(t, db, domain.AgentUsage{TaskID: "task-wait", Provider: "claude", SessionID: "sess-wait", InputTokens: 1200,
		OutputTokens: 340, CacheReadTokens: 5000, CacheCreationTokens: 100, CostUSD: goldenPtr(0.42), Source: "hook",
		CreatedAt: at(3), UpdatedAt: at(6)})
	seed(t, db, domain.AgentUsage{TaskID: "task-done", Provider: "codex", SessionID: "sess-done", InputTokens: 800,
		OutputTokens: 90, Source: "transcript", CreatedAt: at(5), UpdatedAt: at(9)})

	seed(t, db, domain.CommandHistory{Input: "status", Command: "status", Args: `{}`, Status: "ok",
		Result: `{"message":"2 tasks"}`, CreatedAt: at(11)})
	seed(t, db, domain.AuditLog{Actor: "phone#0000c11e", Action: "task.create", Target: "task-wait", Detail: "claude", CreatedAt: at(1)})
	seed(t, db, domain.AuditLog{Actor: "phone#0000c11e", Action: "approval.approve", Target: "appr-2", Detail: "Edit go.mod", CreatedAt: at(8)})

	// Host samples are only returned for recent hours, so they cannot use goldenT0; their
	// created_at is blanked in the golden file.
	for i, cpu := range []float64{12.5, 40} {
		seed(t, db, domain.HostMetric{CPUPercent: cpu, MemPercent: 61.2, DiskPercent: 70.1, Load1: 1.25,
			ActiveSessions: 1, RunningTasks: i + 1, CreatedAt: time.Now().UTC().Add(-time.Duration(10-i) * time.Minute)})
	}
}

type goldenCase struct {
	name, method, path, body string
	// setup runs on the fresh server; a non-empty result replaces path.
	setup func(t *testing.T, s goldenServer) string
	// volatile value paths, blanked before comparison: "a.*.b:kind", where "*" is every
	// array element and kind (time, string, number) is checked before blanking.
	volatile []string
	// webInputOff runs the case with terminal.web_input_enabled false.
	webInputOff bool
}

// TestGoldenResponses locks the REST responses the phone app depends on. Every case
// runs on a fresh server, so mutations do not leak into other cases.
func TestGoldenResponses(t *testing.T) {
	const get, post = http.MethodGet, http.MethodPost
	cases := []goldenCase{
		// Reads.
		{name: "auth-check", method: get, path: "/api/v1/auth/check"},
		{name: "host-status", method: get, path: "/api/v1/host/status",
			volatile: []string{"body.uptime_seconds:number", "body.server_time:time"}},
		{name: "host-resources", method: get, path: "/api/v1/host/resources?hours=72",
			volatile: []string{"body.history.*.created_at:time"}},
		{name: "repositories", method: get, path: "/api/v1/repositories"},
		{name: "tasks", method: get, path: "/api/v1/tasks"},
		{name: "tasks-archived", method: get, path: "/api/v1/tasks?archived=1"},
		{name: "task-detail", method: get, path: "/api/v1/tasks/task-wait"},
		{name: "task-detail-web-input-off", method: get, path: "/api/v1/tasks/task-wait", webInputOff: true},
		{name: "task-detail-done", method: get, path: "/api/v1/tasks/task-done"},
		{name: "task-detail-archived", method: get, path: "/api/v1/tasks/task-old"},
		{name: "task-not-found", method: get, path: "/api/v1/tasks/nope"},
		{name: "task-checks", method: get, path: "/api/v1/tasks/task-done/checks"},
		{name: "sessions", method: get, path: "/api/v1/sessions"},
		{name: "sessions-with-task", method: get, path: "/api/v1/sessions?with_task=1",
			setup: func(t *testing.T, s goldenServer) string {
				// A session whose task is gone carries no task.
				seed(t, s.db, domain.AgentSession{ID: "sess-orphan", TaskID: "task-gone", Provider: "claude",
					TmuxSession: "golden-task-gone", State: domain.SessionEnded, CreatedAt: goldenAt(-5), UpdatedAt: goldenAt(-5)})
				return ""
			}},
		{name: "session-detail", method: get, path: "/api/v1/sessions/sess-wait"},
		{name: "events", method: get, path: "/api/v1/events"},
		{name: "notifications", method: get, path: "/api/v1/notifications"},
		{name: "notifications-unread", method: get, path: "/api/v1/notifications?unread=1&limit=1"},
		{name: "inbox", method: get, path: "/api/v1/inbox", setup: seedInboxFold},
		{name: "inbox-approvals", method: get, path: "/api/v1/inbox?filter=approvals"},
		{name: "inbox-problems", method: get, path: "/api/v1/inbox?filter=problems", setup: seedInboxFold},
		{name: "inbox-unread", method: get, path: "/api/v1/inbox?filter=unread", setup: seedInboxFold},
		{name: "inbox-web-input-off", method: get, path: "/api/v1/inbox", webInputOff: true},
		{name: "inbox-bad-filter", method: get, path: "/api/v1/inbox?filter=nope"},
		// An item stored before the wider masking is masked on the way out.
		{name: "notifications-masked", method: get, path: "/api/v1/notifications?task_id=task-wait&type=agent.waiting_for_input",
			setup: seedInboxFold},
		{name: "approvals", method: get, path: "/api/v1/approvals"},
		{name: "commands", method: get, path: "/api/v1/commands"},
		{name: "command-history", method: get, path: "/api/v1/commands/history"},
		{name: "usage", method: get, path: "/api/v1/usage"},
		{name: "audit", method: get, path: "/api/v1/audit"},

		// Writes that succeed.
		{name: "notification-read", method: post, path: "/api/v1/notifications/note-4/read",
			volatile: []string{"body.read_at:time"}},
		{name: "notifications-read-all", method: post, path: "/api/v1/notifications/read-all"},
		// Command results carry module records in "data".
		{name: "command-list-tasks", method: post, path: "/api/v1/commands/execute", body: `{"command":"list_tasks"}`},
		// Commands address tasks by UUID (prefix), so this one gets a task of its own.
		{name: "command-open-session", method: post, path: "/api/v1/commands/execute",
			body: `{"command":"open_session","args":{"task_id":"abcdef12"}}`,
			setup: func(t *testing.T, s goldenServer) string {
				seed(t, s.db, domain.Task{ID: "abcdef12-0000-4000-8000-000000000001", Title: "Hex task", Provider: "claude",
					Category: "coding", Mode: agent.ModeInteractive, Status: domain.StatusRunning, SessionID: "sess-hex",
					CreatedAt: goldenAt(20), UpdatedAt: goldenAt(20), LastActivityAt: goldenAt(20)})
				seed(t, s.db, domain.AgentSession{ID: "sess-hex", TaskID: "abcdef12-0000-4000-8000-000000000001",
					Provider: "claude", TmuxSession: "golden-abcdef12", WorkingDir: "/golden/repos/app",
					State: domain.SessionActive, LogPath: "/golden/logs/sess-hex.log", CreatedAt: goldenAt(20), UpdatedAt: goldenAt(21)})
				return ""
			}},
		{name: "approve", method: post, body: `{"task_id":"task-wait","note":"looks safe"}`,
			setup: func(t *testing.T, s goldenServer) string {
				rec, _, err := s.approvals.Create(context.Background(), approval.Request{TaskID: "task-wait", SessionID: "sess-wait",
					Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "go vet ./..."}})
				if err != nil {
					t.Fatal(err)
				}
				return "/api/v1/approvals/" + rec.ID + "/approve"
			},
			volatile: []string{"body.id:string", "body.created_at:time", "body.expires_at:time", "body.decided_at:time"}},
		{name: "answer", method: post, body: `{"task_id":"task-wait","answers":{"Which test first?":"login"}}`,
			setup: func(t *testing.T, s goldenServer) string {
				rec, _, err := s.approvals.Create(context.Background(), approval.Request{TaskID: "task-wait", SessionID: "sess-wait",
					Provider: "claude", Action: approval.AskUserQuestion, ToolInput: map[string]any{"questions": []any{
						map[string]any{"question": "Which test first?", "options": []any{
							map[string]any{"label": "login"}, map[string]any{"label": "signup"}}}}}})
				if err != nil {
					t.Fatal(err)
				}
				return "/api/v1/approvals/" + rec.ID + "/answer"
			},
			volatile: []string{"body.id:string", "body.created_at:time", "body.expires_at:time", "body.decided_at:time"}},

		// Refusals: the phone branches on these status codes.
		{name: "approve-not-waiting", method: post, path: "/api/v1/approvals/appr-1/approve", body: `{"task_id":"task-wait"}`},
		{name: "approve-decided", method: post, path: "/api/v1/approvals/appr-2/approve", body: `{"task_id":"task-done"}`},
		{name: "approve-expired", method: post, path: "/api/v1/approvals/appr-3/approve", body: `{"task_id":"task-wait"}`},
		{name: "approve-wrong-task", method: post, path: "/api/v1/approvals/appr-1/approve", body: `{"task_id":"task-done"}`},
		{name: "approve-unknown", method: post, path: "/api/v1/approvals/nope/approve", body: `{"task_id":"task-wait"}`},
		{name: "answer-not-question", method: post, path: "/api/v1/approvals/appr-1/answer",
			body: `{"task_id":"task-wait","answers":{"a":"b"}}`},
		{name: "task-cancel-finished", method: post, path: "/api/v1/tasks/task-done/cancel"},
		{name: "command-unknown", method: post, path: "/api/v1/commands/execute", body: `{"command":"nope"}`},
		{name: "command-invalid-params", method: post, path: "/api/v1/commands/execute",
			body: `{"command":"task_status","args":{}}`},
		{name: "command-bad-confirmation", method: post, path: "/api/v1/commands/execute",
			body: `{"command":"cancel_task","args":{"task_id":"abcdef12"},"confirm_token":"bad"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := newGoldenServerConfig(t, "#!/bin/sh\necho \"can't find session\" >&2\nexit 1\n", !c.webInputOff)
			path := c.path
			if c.setup != nil {
				if p := c.setup(t, srv); p != "" {
					path = p
				}
			}
			req := httptest.NewRequest(c.method, path, strings.NewReader(c.body))
			req.Host = "127.0.0.1:8080"
			req.Header.Set("Authorization", "Bearer "+srv.token)
			if c.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			srv.h.ServeHTTP(w, req)
			var body any
			decodeGoldenJSON(t, w.Body.Bytes(), &body)
			checkGolden(t, c.name, map[string]any{"status": w.Code, "body": body}, c.volatile)
		})
	}
}

// TestGoldenStreamFrames locks the WebSocket envelope: hello, then replayed events.
func TestGoldenStreamFrames(t *testing.T) {
	srv := newGoldenServer(t)
	ts := httptest.NewServer(srv.h)
	defer ts.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "auth", "token": srv.token, "since": 3}); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var frames []any
	for range 4 { // hello + events 4, 5, 6
		_, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		var f any
		decodeGoldenJSON(t, msg, &f)
		frames = append(frames, f)
	}
	checkGolden(t, "stream", frames, nil)
}

// decodeGoldenJSON keeps numbers as written, so 1 and 1.0 stay distinguishable.
func decodeGoldenJSON(t *testing.T, b []byte, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("response is not JSON: %v: %.300s", err, b)
	}
}

// checkGolden compares v with testdata/golden/<name>.json, after blanking the values at
// the volatile paths. Keys are never removed, so a renamed or dropped field fails.
func checkGolden(t *testing.T, name string, v any, volatile []string) {
	t.Helper()
	for _, p := range volatile {
		spec, kind, _ := strings.Cut(p, ":")
		blankValue(v, strings.Split(spec, "."), kind)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		t.Fatal(err)
	}
	got := buf.String()
	file := filepath.Join("testdata", "golden", name+".json")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s: the JSON contract changed.\n%s\nIf the change is intended, rerun with -update and review the diff.",
			name, file, firstGoldenDiff(string(want), got))
	}
}

// blankValue replaces the value at path with a placeholder naming its kind, keeping the
// key. A value of another kind is replaced with a marker that fails the comparison, so
// a time turned into a number is still caught.
func blankValue(v any, path []string, kind string) {
	if len(path) == 0 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		if val, ok := x[path[0]]; ok {
			if len(path) == 1 {
				x[path[0]] = placeholder(val, kind)
			} else {
				blankValue(val, path[1:], kind)
			}
		}
	case []any:
		if path[0] != "*" {
			return
		}
		for i := range x {
			if len(path) == 1 {
				x[i] = placeholder(x[i], kind)
			} else {
				blankValue(x[i], path[1:], kind)
			}
		}
	}
}

func placeholder(val any, kind string) string {
	ok := false
	switch kind {
	case "time":
		s, isString := val.(string)
		_, err := time.Parse(time.RFC3339Nano, s)
		ok = isString && err == nil
	case "string":
		_, ok = val.(string)
	case "number":
		_, ok = val.(json.Number)
	}
	if !ok {
		return "<not a " + kind + ">"
	}
	return "<" + kind + ">"
}

func firstGoldenDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return "line " + strconv.Itoa(i+1) + ":\n  want: " + wl + "\n  got:  " + gl
		}
	}
	return ""
}

// seedInboxFold gives task-wait an older, read question (folded into the newest one) and a
// stored reply with a secret from before the wider masking (masked on the way out).
func seedInboxFold(t *testing.T, s goldenServer) string {
	t.Helper()
	read := goldenAt(5)
	seed(t, s.db, domain.Notification{ID: "note-old", EventSeq: 2, EventID: "ev-old", Type: event.AgentWaitingInput,
		Source: "claude", Severity: event.SevWarning, TaskID: "task-wait", SessionID: "sess-wait", Message: "Waiting for input",
		Detail: "Set DB_PASSWORD=hunter22 first?", Actions: `[{"id":"open_terminal","label":"Open terminal"},{"id":"open_task","label":"Open task"},{"id":"complete","label":"Mark done"}]`,
		ReadAt: &read, CreatedAt: goldenAt(4)})
	return ""
}
