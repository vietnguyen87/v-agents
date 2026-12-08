package command

import (
	"errors"
	"path/filepath"
	"testing"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage/sqlite"
)

func TestParseEnglishAndVietnamese(t *testing.T) {
	cases := []struct{ text, cmd, lang, id string }{
		{"how much did the agents cost?", "usage", "en", ""},
		{"chi phí sử dụng hôm nay", "usage", "vi", ""},
		{"how is the host doing?", "host_status", "en", ""},
		{"tình trạng máy chủ", "host_status", "vi", ""},
		{"what is running", "list_tasks", "en", ""},
		{"danh sách task đang chạy", "list_tasks", "vi", ""},
		{"status of task 1a2b3c4d", "task_status", "en", "1a2b3c4d"},
		{"trạng thái task 1a2b3c4d", "task_status", "vi", "1a2b3c4d"},
		{"cancel 1a2b3c4d", "cancel_task", "en", "1a2b3c4d"},
		{"hủy task 1a2b3c4d", "cancel_task", "vi", "1a2b3c4d"},
		{"bắt đầu task 1a2b3c4d", "start_task", "vi", "1a2b3c4d"},
		{"open terminal for 1a2b3c4d", "open_session", "en", "1a2b3c4d"},
		{"mở phiên 1a2b3c4d", "open_session", "vi", "1a2b3c4d"},
		{"kiểm tra repo api-server", "doctor", "vi", ""},
		{"tell me a joke", "", "en", ""},
	}
	for _, c := range cases {
		in := Parse(c.text)
		if in.Command != c.cmd || in.Language != c.lang || in.Args["task_id"] != c.id {
			t.Errorf("Parse(%q) = %s/%s/%v, want %s/%s/%s", c.text, in.Command, in.Language, in.Args, c.cmd, c.lang, c.id)
		}
	}
	if in := Parse("kiểm tra repo api-server"); in.Args["repo"] != "api-server" {
		t.Errorf("repo arg = %q", in.Args["repo"])
	}
}

func TestValidationAndConfirmation(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(db, event.NewBus(sqlite.NewEventStore(db), sqlite.NewTxRunner(db), domain.SystemClock, discard()), nil)
	ran := 0
	r.Register(Command{Name: "cancel_task", Permission: PermWrite, Params: []Param{{Name: "task_id", Type: "task_id", Required: true}},
		Handler: func(Context) (Result, error) { ran++; return Result{Text: "ok"}, nil }})

	for _, bad := range []map[string]string{{}, {"task_id": "$(reboot)"}, {"task_id": "1a2b3c4d", "extra": "x"}} {
		if _, err := r.Execute(ExecuteRequest{Command: "cancel_task", Args: bad}, "t"); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("args %v: err = %v, want invalid params", bad, err)
		}
	}
	if _, err := r.Execute(ExecuteRequest{Command: "rm"}, "t"); !errors.Is(err, ErrUnknownCommand) {
		t.Errorf("unknown command: %v", err)
	}
	args := map[string]string{"task_id": "1a2b3c4d"}
	res, err := r.Execute(ExecuteRequest{Command: "cancel_task", Args: args}, "t")
	if err != nil || !res.NeedsConfirmation || ran != 0 {
		t.Fatalf("first call must only ask for confirmation: %+v %v ran=%d", res, err, ran)
	}
	other := map[string]string{"task_id": "ffffffff"}
	if _, err := r.Execute(ExecuteRequest{Command: "cancel_task", Args: other, ConfirmToken: res.ConfirmToken}, "t"); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("token reused for different args: %v", err)
	}
	// The token was consumed by the mismatched attempt; ask again.
	res, _ = r.Execute(ExecuteRequest{Command: "cancel_task", Args: args}, "t")
	if _, err := r.Execute(ExecuteRequest{Command: "cancel_task", Args: args, ConfirmToken: res.ConfirmToken}, "t"); err != nil || ran != 1 {
		t.Fatalf("confirmed call failed: %v ran=%d", err, ran)
	}
	if _, err := r.Execute(ExecuteRequest{Command: "cancel_task", Args: args, ConfirmToken: res.ConfirmToken}, "t"); !errors.Is(err, ErrConfirmation) {
		t.Fatal("confirmation token must be single use")
	}
}
