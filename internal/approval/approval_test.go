package approval

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

func newManager(t *testing.T, timeout time.Duration) *Manager {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	return NewManager(db, timeout)
}

func TestDecisionIsDeliveredOnce(t *testing.T) {
	m := newManager(t, time.Minute)
	rec, wait, err := m.Create(Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "rm -rf build"}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.RiskLevel != "high" || rec.Target != "rm -rf build" {
		t.Fatalf("risk/target = %s/%s", rec.RiskLevel, rec.Target)
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "other", Approve: true}); !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-wait:
		if !d.Allow {
			t.Fatal("decision not allow")
		}
	default:
		t.Fatal("decision not delivered to waiter")
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: false}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := m.Decide(Response{ID: "nope", TaskID: "t1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestExpiredAndOrphanedRequestsAreRefused(t *testing.T) {
	m := newManager(t, 50*time.Millisecond)
	rec, _, _ := m.Create(Request{TaskID: "t1", Provider: "claude", Action: "Write", ToolInput: map[string]any{"file_path": "a.go"}})
	time.Sleep(80 * time.Millisecond)
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}

	m2 := newManager(t, time.Minute)
	rec2, _, _ := m2.Create(Request{TaskID: "t2", Provider: "claude", Action: "Bash"})
	m2.ExpireAllPending("restart") // e.g. daemon restarted: nobody is waiting any more
	if _, err := m2.Decide(Response{ID: rec2.ID, TaskID: "t2", Approve: true}); err == nil {
		t.Fatal("decision accepted although no provider hook is waiting")
	}
	var after storage.ApprovalRequest
	m2.db.First(&after, "id = ?", rec2.ID)
	if after.Status == storage.ApprovalApproved {
		t.Fatal("orphaned request recorded as approved")
	}
}

func TestRiskLevels(t *testing.T) {
	cases := map[string]string{"Read": "low", "Edit": "medium", "apply_patch": "medium", "Bash:ls -la": "medium", "Bash:git push --force": "high", "Bash:sudo rm x": "high"}
	for in, want := range cases {
		action, cmd := in, ""
		if i := len("Bash:"); len(in) > i && in[:i] == "Bash:" {
			action, cmd = "Bash", in[i:]
		}
		if got := Risk(action, map[string]any{"command": cmd}); got != want {
			t.Errorf("Risk(%q) = %s, want %s", in, got, want)
		}
	}
}
