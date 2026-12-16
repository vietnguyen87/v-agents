package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
)

// A request stored cut is refused for approval with 409 and a clear message, and can still
// be rejected; the list carries the fields the web app needs to show it.
func TestApprovalAPIRefusesCutInput(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	approvals := testApprovals(db)
	s := &Server{d: Deps{Approvals: approvals, Audit: security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, slog.New(slog.NewTextHandler(io.Discard, nil)))}}
	r := gin.New()
	r.GET("/approvals", s.listApprovals)
	r.POST("/approvals/:id/approve", s.approve)
	r.POST("/approvals/:id/reject", s.reject)
	call := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}

	rec, _, _ := approvals.Create(context.Background(), approval.Request{TaskID: "t1", Provider: "claude", Action: "Bash",
		ToolInput: map[string]any{"command": strings.Repeat("x", 9000)}})
	code, body := call(http.MethodGet, "/approvals", "")
	var list struct {
		Approvals []map[string]any `json:"approvals"`
	}
	json.Unmarshal([]byte(body), &list)
	if code != http.StatusOK || len(list.Approvals) != 1 || list.Approvals[0]["input_cut"] != true ||
		list.Approvals[0]["inbox_fit"] != false || list.Approvals[0]["target_shown"] == nil {
		t.Fatalf("list: %d %.300s", code, body)
	}
	if code, body := call(http.MethodPost, "/approvals/"+rec.ID+"/approve", `{"task_id":"t1"}`); code != http.StatusConflict ||
		!strings.Contains(body, "too long to review on the phone") {
		t.Fatalf("approve cut input: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, "/approvals/"+rec.ID+"/reject", `{"task_id":"t1"}`); code != http.StatusOK {
		t.Fatalf("reject cut input: %d %s", code, body)
	}
}

// The answer route maps refusals to clear status codes and audits every attempt.
func TestApprovalAPIAnswer(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	approvals := testApprovals(db)
	s := &Server{d: Deps{Approvals: approvals, Audit: security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, slog.New(slog.NewTextHandler(io.Discard, nil)))}}
	r := gin.New()
	r.POST("/approvals/:id/approve", s.approve)
	r.POST("/approvals/:id/answer", s.answer)
	call := func(path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	rec, wait, _ := approvals.Create(context.Background(), approval.Request{TaskID: "t1", Provider: "claude", Action: approval.AskUserQuestion,
		ToolInput: map[string]any{"questions": []any{map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "A"}}}}}})
	if code, body := call("/approvals/"+rec.ID+"/approve", `{"task_id":"t1"}`); code != http.StatusConflict ||
		!strings.Contains(body, "choose an answer") {
		t.Fatalf("approve a question: %d %s", code, body)
	}
	if code, body := call("/approvals/"+rec.ID+"/answer", `{"task_id":"t1","answers":{"Other?":"A"}}`); code != http.StatusBadRequest {
		t.Fatalf("wrong question: %d %s", code, body)
	}
	if code, body := call("/approvals/nope/answer", `{"task_id":"t1","answers":{"Which?":"A"}}`); code != http.StatusNotFound {
		t.Fatalf("unknown request: %d %s", code, body)
	}
	if code, body := call("/approvals/"+rec.ID+"/answer", `{"task_id":"t1","answers":{"Which?":"A"}}`); code != http.StatusOK ||
		!strings.Contains(body, `"status":"answered"`) {
		t.Fatalf("answer: %d %s", code, body)
	}
	if d := <-wait; d.Answers["Which?"] != "A" {
		t.Fatalf("delivered %+v", d)
	}
	if code, _ := call("/approvals/"+rec.ID+"/answer", `{"task_id":"t1","answers":{"Which?":"A"}}`); code != http.StatusConflict {
		t.Fatalf("second answer: %d, want 409", code)
	}
}

// When the database fails during a decision the phone gets 503 with a "try again"
// message, not 404 (the request exists) and not the database's own error text.
func TestApprovalAPIStoreFailureIsUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	approvals := testApprovals(db)
	s := &Server{d: Deps{Approvals: approvals, Audit: security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, slog.New(slog.NewTextHandler(io.Discard, nil)))}}
	r := gin.New()
	r.POST("/approvals/:id/approve", s.approve)
	r.POST("/approvals/:id/answer", s.answer)
	rec, _, _ := approvals.Create(context.Background(), approval.Request{TaskID: "t1", Provider: "claude", Action: "Bash",
		ToolInput: map[string]any{"command": "ls"}})
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.Close()
	for _, path := range []string{"/approvals/" + rec.ID + "/approve", "/approvals/" + rec.ID + "/answer"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"task_id":"t1","answers":{"q":"a"}}`)))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "try again") ||
			strings.Contains(w.Body.String(), "closed") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}
