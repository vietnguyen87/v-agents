package command

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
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

// memHistory is an in-memory HistoryRepository, newest last.
type memHistory struct{ rows []domain.CommandHistory }

// Insert fails on a cancelled ctx, as the database does.
func (m *memHistory) Insert(ctx context.Context, h domain.CommandHistory) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.rows = append(m.rows, h)
	return nil
}

func (m *memHistory) Recent(_ context.Context, limit int) ([]domain.CommandHistory, error) {
	var out []domain.CommandHistory
	for i := len(m.rows) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.rows[i])
	}
	return out, nil
}

func (m *memHistory) statuses() string {
	var s []string
	for _, h := range m.rows {
		s = append(s, h.Status)
	}
	return strings.Join(s, ",")
}

type recEvents struct{ drafts []event.Draft }

func (r *recEvents) Publish(_ context.Context, d event.Draft) (domain.Event, error) {
	r.drafts = append(r.drafts, d)
	return domain.Event{}, nil
}

type recAudit struct{ actions []string }

func (r *recAudit) Record(ctx context.Context, actor, action, target, detail string) {
	if ctx.Err() != nil {
		return // the real Auditor detaches from cancellation; a cancelled ctx here is a bug
	}
	r.actions = append(r.actions, actor+" "+action+" "+detail)
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type regFixture struct {
	r       *Registry
	history *memHistory
	events  *recEvents
	audit   *recAudit
	clock   *clock
}

func newRegistry() regFixture {
	f := regFixture{history: &memHistory{}, events: &recEvents{}, audit: &recAudit{},
		clock: &clock{t: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)}}
	f.r = NewRegistry(f.history, f.events, f.audit, f.clock.now)
	return f
}

func TestValidationAndConfirmation(t *testing.T) {
	f := newRegistry()
	r, ctx := f.r, context.Background()
	ran := 0
	r.Register(Command{Name: "cancel_task", Permission: PermWrite, Params: []Param{{Name: "task_id", Type: "task_id", Required: true}},
		Handler: func(context.Context, Context) (Result, error) { ran++; return Result{Text: "ok"}, nil }})

	for _, bad := range []map[string]string{{}, {"task_id": "$(reboot)"}, {"task_id": "1a2b3c4d", "extra": "x"}} {
		if _, err := r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: bad}, "t"); !errors.Is(err, ErrInvalidParams) {
			t.Errorf("args %v: err = %v, want invalid params", bad, err)
		}
	}
	if _, err := r.Execute(ctx, ExecuteRequest{Command: "rm"}, "t"); !errors.Is(err, ErrUnknownCommand) {
		t.Errorf("unknown command: %v", err)
	}
	args := map[string]string{"task_id": "1a2b3c4d"}
	res, err := r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: args}, "t")
	if err != nil || !res.NeedsConfirmation || ran != 0 {
		t.Fatalf("first call must only ask for confirmation: %+v %v ran=%d", res, err, ran)
	}
	other := map[string]string{"task_id": "ffffffff"}
	if _, err := r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: other, ConfirmToken: res.ConfirmToken}, "t"); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("token reused for different args: %v", err)
	}
	// The token was consumed by the mismatched attempt; ask again.
	res, _ = r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: args}, "t")
	if _, err := r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: args, ConfirmToken: res.ConfirmToken}, "t"); err != nil || ran != 1 {
		t.Fatalf("confirmed call failed: %v ran=%d", err, ran)
	}
	if _, err := r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: args, ConfirmToken: res.ConfirmToken}, "t"); !errors.Is(err, ErrConfirmation) {
		t.Fatal("confirmation token must be single use")
	}
	want := "rejected,rejected,rejected,rejected,awaiting_confirmation,rejected,awaiting_confirmation,ok,rejected"
	if got := f.history.statuses(); got != want {
		t.Errorf("history statuses = %s\nwant %s", got, want)
	}
	if len(f.audit.actions) != 1 || f.audit.actions[0] != "t command.cancel_task write" {
		t.Errorf("audit = %v, want one entry for the executed command", f.audit.actions)
	}
}

// A confirmation token expires two minutes after it was issued.
func TestConfirmationExpires(t *testing.T) {
	f := newRegistry()
	ctx := context.Background()
	f.r.Register(Command{Name: "start_task", Permission: PermWrite, Params: []Param{{Name: "task_id", Type: "task_id", Required: true}},
		Preview: func(_ context.Context, c Context) (string, error) { return "Start " + c.Args["task_id"] + "?", nil },
		Handler: func(context.Context, Context) (Result, error) { return Result{Text: "started"}, nil }})
	req := ExecuteRequest{Command: "start_task", Args: map[string]string{"task_id": "1a2b3c4d"}, Language: "vi"}
	res, _ := f.r.Execute(ctx, req, "t")
	if res.Text != "Start 1a2b3c4d?\nXác nhận để thực hiện." {
		t.Errorf("confirmation text = %q", res.Text)
	}
	f.clock.t = f.clock.t.Add(2*time.Minute + time.Second)
	req.ConfirmToken = res.ConfirmToken
	if _, err := f.r.Execute(ctx, req, "t"); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("expired token: %v, want ErrConfirmation", err)
	}
	req.ConfirmToken = ""
	res, _ = f.r.Execute(ctx, req, "t")
	f.clock.t = f.clock.t.Add(2 * time.Minute)
	req.ConfirmToken = res.ConfirmToken
	if got, err := f.r.Execute(ctx, req, "t"); err != nil || got.Text != "started" {
		t.Fatalf("token at exactly two minutes: %+v %v", got, err)
	}
}

// A failing preview or handler is recorded and returned; nothing is audited.
func TestFailuresAreRecorded(t *testing.T) {
	f := newRegistry()
	ctx := context.Background()
	boom := errors.New("boom")
	f.r.Register(Command{Name: "start_task", Permission: PermWrite, Preview: func(context.Context, Context) (string, error) { return "", boom }})
	f.r.Register(Command{Name: "usage", Permission: PermRead, Handler: func(context.Context, Context) (Result, error) { return Result{}, boom }})
	if _, err := f.r.Execute(ctx, ExecuteRequest{Command: "start_task"}, "t"); !errors.Is(err, boom) {
		t.Errorf("preview error: %v", err)
	}
	if _, err := f.r.Execute(ctx, ExecuteRequest{Command: "usage"}, "t"); !errors.Is(err, boom) {
		t.Errorf("handler error: %v", err)
	}
	if got := f.history.statuses(); got != "rejected,failed" || f.history.rows[1].Result != "boom" {
		t.Errorf("history = %+v", f.history.rows)
	}
	if len(f.audit.actions) != 0 {
		t.Errorf("failures audited: %v", f.audit.actions)
	}
}

// History redacts secrets in the input and result, keeps the args as JSON, cuts long
// results, and is read newest first with a capped limit. A cancelled request still
// leaves its record.
func TestHistoryEntries(t *testing.T) {
	f := newRegistry()
	f.r.Register(Command{Name: "usage", Permission: PermRead, Handler: func(context.Context, Context) (Result, error) {
		return Result{Text: "token pat_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA " + strings.Repeat("x", 5000)}, nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.r.Execute(ctx, ExecuteRequest{Command: "usage", Input: "usage pat_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"}, "t"); err != nil {
		t.Fatal(err)
	}
	h := f.history.rows[0]
	if strings.Contains(h.Input, "pat_BBBB") || strings.Contains(h.Result, "pat_AAAA") || len(h.Result) > 4000 {
		t.Errorf("history entry leaks a secret or is too long: input %q, result %d bytes", h.Input, len(h.Result))
	}
	if h.Command != "usage" || h.Args != "{}" || h.Status != "ok" || !h.CreatedAt.Equal(f.clock.t) {
		t.Errorf("history entry = %+v", h)
	}
	for i := 0; i < 250; i++ {
		f.history.rows = append(f.history.rows, domain.CommandHistory{ID: int64(i)})
	}
	for _, c := range []struct{ in, want int }{{0, 50}, {201, 50}, {200, 200}, {3, 3}} {
		if got, _ := f.r.History(context.Background(), c.in); len(got) != c.want {
			t.Errorf("History(%d) returned %d, want %d", c.in, len(got), c.want)
		}
	}
}

// Only doctor publishes an event, with the first line of its report.
func TestDoctorPublishesAnEvent(t *testing.T) {
	f := newRegistry()
	ctx := context.Background()
	for _, name := range []string{"doctor", "usage"} {
		f.r.Register(Command{Name: name, Permission: PermRead, Handler: func(context.Context, Context) (Result, error) {
			return Result{Text: "app (main)\n  ✓ git"}, nil
		}})
		f.r.Execute(ctx, ExecuteRequest{Command: name}, "t")
	}
	if len(f.events.drafts) != 1 {
		t.Fatalf("events = %+v, want one for doctor", f.events.drafts)
	}
	if d := f.events.drafts[0]; d.Type != event.ToolCompleted || d.Source != "command:doctor" || d.Message != "app (main)" {
		t.Errorf("doctor event = %+v", d)
	}
}

// Without events or audit the registry still runs commands.
func TestOptionalCollaborators(t *testing.T) {
	r := NewRegistry(&memHistory{}, nil, nil, time.Now)
	r.Register(Command{Name: "doctor", Permission: PermRead, Handler: func(context.Context, Context) (Result, error) { return Result{Text: "ok"}, nil }})
	if _, err := r.Execute(context.Background(), ExecuteRequest{Command: "doctor"}, "t"); err != nil {
		t.Fatal(err)
	}
	if l := r.List(); len(l) != 1 || l[0].Name != "doctor" {
		t.Fatalf("List = %+v", l)
	}
}
