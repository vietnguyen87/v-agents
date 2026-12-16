package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
)

// A task that cannot be read because the database fails answers 503 "try again", not
// 404 (it may well exist) and not the database's own error text. A missing task is 404.
func TestTaskStoreFailureIsUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s := &Server{d: Deps{Tasks: testTasks(db, log, task.Options{MaxConcurrent: 1})}}
	r := gin.New()
	r.GET("/tasks/:id", s.getTask)
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t1", nil))
		return w
	}
	if w := get(); w.Code != http.StatusNotFound {
		t.Fatalf("missing task: %d %s, want 404", w.Code, w.Body.String())
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.Close()
	if w := get(); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "try again") ||
		strings.Contains(w.Body.String(), "closed") {
		t.Fatalf("store failure: %d %s, want 503 try again", w.Code, w.Body.String())
	}
}
