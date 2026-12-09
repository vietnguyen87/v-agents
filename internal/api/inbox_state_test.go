package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
)

// TestListNotificationsAttachesState checks that each Inbox item says whether it still needs
// the user and, when it no longer does, how it ended; and that the newest-item rules look at
// every stored item, not only the listed ones.
func TestListNotificationsAttachesState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	approvals := approval.NewManager(db, time.Minute)
	tasks := task.NewManager(db, testBus(db, log), nil, nil, nil, approvals,
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	now := time.Now().UTC()

	for id, st := range map[string]storage.TaskStatus{
		"appr": storage.StatusWaitingForApproval, "screen": storage.StatusWaitingForApproval,
		"again": storage.StatusWaitingForApproval, "wait": storage.StatusWaitingForInput,
		"done": storage.StatusCompleted, "cancel": storage.StatusCancelled,
	} {
		db.Create(&storage.Task{ID: id, Title: id, Provider: "codex", Category: "coding", Mode: agent.ModeInteractive,
			Status: st, WorkingDir: "/repos/" + id, Archived: id == "done", CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	}
	for _, a := range []storage.ApprovalRequest{
		{ID: "p-short", TaskID: "appr", Status: storage.ApprovalPending, Target: "go test ./..."},
		{ID: "p-long", TaskID: "again", Status: storage.ApprovalPending, Target: strings.Repeat("x", 200)},
		{ID: "a-rej", TaskID: "done", Status: storage.ApprovalRejected, Target: "rm -rf build"},
	} {
		a.Action, a.CreatedAt, a.ExpiresAt = "Bash", now, now.Add(time.Minute)
		db.Create(&a)
	}
	type note struct {
		seq             int64
		typ, task, appr string
	}
	for _, n := range []note{
		{1, event.AgentPermission, "appr", "p-short"},
		{2, event.AgentPermission, "done", "a-rej"},
		{3, event.AgentPermission, "screen", ""}, // older screen of a task still on a screen
		{4, event.AgentPermission, "screen", ""},
		{5, event.AgentPermission, "again", ""}, // screen passed, then a structured request
		{6, event.AgentPermission, "again", "p-long"},
		{7, event.AgentWaitingInput, "wait", ""},
		{8, event.AgentWaitingInput, "wait", ""},
		{9, event.AgentWaitingInput, "done", ""},
		{10, event.AgentPermission, "cancel", ""},
		{11, event.AgentWaitingInput, "gone", ""},
		{12, event.AgentPermission, "done", "gone-approval"},
		{13, event.AgentCompleted, "done", ""},
	} {
		id := string(rune('a' + n.seq))
		db.Create(&storage.Notification{ID: id, EventSeq: n.seq, EventID: id, Type: n.typ, Severity: "warning",
			TaskID: n.task, ApprovalID: n.appr, Message: n.typ, Actions: "[]", CreatedAt: now})
	}

	s := &Server{d: Deps{Tasks: tasks, Approvals: approvals, Inbox: testInbox(db, log), Log: log}}
	r := gin.New()
	r.GET("/notifications", s.listNotifications)
	get := func(q string) map[int64]inboxItem {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/notifications"+q, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		var resp struct {
			Notifications []inboxItem `json:"notifications"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := map[int64]inboxItem{}
		for _, it := range resp.Notifications {
			out[it.EventSeq] = it
		}
		return out
	}

	got := get("")
	want := map[int64]struct {
		open     bool
		outcome  string
		inboxFit bool
	}{
		1: {true, "", true}, 2: {false, "rejected", false},
		3: {false, "answered", false}, 4: {true, "", false},
		5: {false, "answered", false}, 6: {true, "", false},
		7: {false, "replied", false}, 8: {true, "", false},
		9: {false, "task_completed", false}, 10: {false, "task_cancelled", false},
		11: {false, "closed", false}, 12: {false, "closed", false},
		13: {false, "", false},
	}
	for seq, w := range want {
		it, ok := got[seq]
		if !ok {
			t.Fatalf("item %d missing", seq)
		}
		if it.Open != w.open || it.Outcome != w.outcome || it.InboxFit != w.inboxFit {
			t.Errorf("item %d (%s, task %s): open=%v outcome=%q inbox_fit=%v, want %v %q %v",
				seq, it.Type, it.TaskID, it.Open, it.Outcome, it.InboxFit, w.open, w.outcome, w.inboxFit)
		}
	}
	if tr := got[9].Task; tr == nil || tr.Status != storage.StatusCompleted || tr.WorkingDir != "/repos/done" {
		t.Errorf("archived task's ref = %+v, want COMPLETED in /repos/done", tr)
	}
	if got[11].Task != nil {
		t.Errorf("unknown task got a ref: %+v", got[11].Task)
	}

	// A cut list still knows the newest items: with only the oldest of each pair listed, the
	// open ones stay open and the older ones stay closed.
	db.Model(&storage.Notification{}).Where("event_seq IN ?", []int64{4, 8}).Update("read_at", now)
	unread := get("?unread=1")
	if it := unread[3]; it.Open || it.Outcome != "answered" {
		t.Errorf("older screen in an unread-only list: open=%v outcome=%q", it.Open, it.Outcome)
	}
	if it := unread[7]; it.Open || it.Outcome != "replied" {
		t.Errorf("older question in an unread-only list: open=%v outcome=%q", it.Open, it.Outcome)
	}
}

// TestInboxCarriesOpenQuestion checks that an open agent question comes with its questions,
// so the Inbox can answer it in place, and that an answered one closes as "answered".
func TestInboxCarriesOpenQuestion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	approvals := approval.NewManager(db, time.Minute)
	tasks := task.NewManager(db, testBus(db, log), nil, nil, nil, approvals,
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	now := time.Now().UTC()
	db.Create(&storage.Task{ID: "q", Title: "q", Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
		Status: storage.StatusWaitingForApproval, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	input := `{"questions":[{"question":"Which database?","header":"DB","options":[{"label":"SQLite","description":"file"}],"multiSelect":false}]}`
	for _, a := range []storage.ApprovalRequest{
		{ID: "open", Status: storage.ApprovalPending, ToolInput: input},
		{ID: "cut", Status: storage.ApprovalPending, ToolInput: input[:40] + "…", InputCut: true},
		{ID: "done", Status: storage.ApprovalAnswered, ToolInput: input},
	} {
		a.TaskID, a.Action, a.CreatedAt, a.ExpiresAt = "q", approval.AskUserQuestion, now, now.Add(time.Minute)
		db.Create(&a)
	}
	for i, appr := range []string{"open", "cut", "done"} {
		db.Create(&storage.Notification{ID: appr, EventSeq: int64(i + 1), EventID: appr, Type: event.AgentPermission,
			Severity: "warning", TaskID: "q", ApprovalID: appr, Message: "q", Actions: "[]", CreatedAt: now})
	}
	s := &Server{d: Deps{Tasks: tasks, Approvals: approvals, Inbox: testInbox(db, log), Log: log}}
	r := gin.New()
	r.GET("/notifications", s.listNotifications)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/notifications", nil))
	var resp struct {
		Notifications []inboxItem `json:"notifications"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	got := map[string]inboxItem{}
	for _, it := range resp.Notifications {
		got[it.ApprovalID] = it
	}
	if qs := got["open"].Questions; len(qs) != 1 || qs[0].Question != "Which database?" || qs[0].Options[0].Label != "SQLite" {
		t.Errorf("open question = %+v", qs)
	}
	if it := got["cut"]; !it.Open || it.Questions != nil {
		t.Errorf("cut question: open=%v questions=%v, want open without questions", it.Open, it.Questions)
	}
	if it := got["done"]; it.Open || it.Outcome != "answered" || it.Questions != nil {
		t.Errorf("answered question: open=%v outcome=%q questions=%v", it.Open, it.Outcome, it.Questions)
	}
}
