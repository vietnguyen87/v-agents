package approval

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// askInput is an AskUserQuestion input as Claude sends it: one single-select and one
// multi-select question.
func askInput() map[string]any {
	return map[string]any{"questions": []any{
		map[string]any{"question": "Which database?", "header": "DB", "multiSelect": false,
			"options": []any{map[string]any{"label": "SQLite", "description": "file"}, map[string]any{"label": "Postgres", "description": "server"}}},
		map[string]any{"question": "Which checks?", "header": "Checks", "multiSelect": true,
			"options": []any{map[string]any{"label": "Unit"}, map[string]any{"label": "Lint"}}},
	}}
}

func newQuestion(t *testing.T, m *Manager) (domain.ApprovalRequest, <-chan Decision) {
	t.Helper()
	rec, wait, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: AskUserQuestion, ToolInput: askInput()})
	if err != nil {
		t.Fatal(err)
	}
	return rec, wait
}

func TestQuestionRequestShape(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	rec, _ := newQuestion(t, m)
	if rec.Target != "Which database? / Which checks?" || rec.RiskLevel != "low" {
		t.Fatalf("target/risk = %q/%s", rec.Target, rec.RiskLevel)
	}
	if got := Describe(rec); got != "claude asks: Which database? / Which checks?" {
		t.Fatalf("describe = %q", got)
	}
	// After the call ran, Claude's input also holds the answers: the target must not change.
	after := askInput()
	after["answers"] = map[string]any{"Which database?": "SQLite"}
	if got := TargetFor(AskUserQuestion, after); got != rec.Target {
		t.Fatalf("target after answers = %q", got)
	}
	if rec.InboxFit {
		t.Fatal("a question must never get the one-tap quick Approve")
	}
}

// In any other tool's input a "questions" field is model-controlled text: it must not hide
// what the tool does from the phone or from the risk check.
func TestDecoyQuestionsDoNotMaskOtherTools(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	input := map[string]any{"sql": "DROP TABLE users; -- secret", "questions": askInput()["questions"]}
	rec, _, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "mcp__db__execute", ToolInput: input})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Target, "DROP TABLE users") || rec.RiskLevel != "high" {
		t.Fatalf("target/risk = %q/%s", rec.Target, rec.RiskLevel)
	}
	if got := TargetFor("Bash", map[string]any{"command": "ls", "questions": askInput()["questions"]}); got != "ls" {
		t.Fatalf("Bash target = %q", got)
	}
}

func TestAnswerIsDeliveredOnce(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	rec, wait := newQuestion(t, m)
	got, err := m.Answer(ctx, rec.ID, "t1", map[string]string{"Which database?": " MySQL in Docker ", "Which checks?": "Unit, Lint"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.ApprovalAnswered {
		t.Fatalf("status = %s", got.Status)
	}
	select {
	case d := <-wait:
		if !d.Allow || d.Answers["Which database?"] != "MySQL in Docker" || d.Answers["Which checks?"] != "Unit, Lint" {
			t.Fatalf("decision = %+v", d)
		}
	default:
		t.Fatal("answer not delivered")
	}
	if _, err := m.Answer(ctx, rec.ID, "t1", map[string]string{"Which database?": "SQLite", "Which checks?": "Unit"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second answer: %v", err)
	}
}

func TestAnswerRefusals(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	rec, wait := newQuestion(t, m)
	both := func(a, b string) map[string]string {
		return map[string]string{"Which database?": a, "Which checks?": b}
	}
	cases := []struct {
		name    string
		task    string
		answers map[string]string
		want    error
	}{
		{"wrong task", "t2", both("SQLite", "Unit"), ErrMismatch},
		{"missing answer", "t1", map[string]string{"Which database?": "SQLite"}, ErrBadAnswer},
		{"empty answer", "t1", both("SQLite", "  "), ErrBadAnswer},
		{"unknown question", "t1", map[string]string{"Which database?": "SQLite", "Which checks?": "Unit", "Other?": "x"}, ErrBadAnswer},
		{"too long", "t1", both(strings.Repeat("x", maxAnswer+1), "Unit"), ErrBadAnswer},
	}
	for _, c := range cases {
		if _, err := m.Answer(ctx, rec.ID, c.task, c.answers); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	select {
	case d := <-wait:
		t.Fatalf("refused answer was delivered: %+v", d)
	default:
	}
	// Approve alone does nothing in Claude for a question: refused. Reject stays allowed.
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrAnswerRequired) {
		t.Fatalf("approve: %v", err)
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: false, Note: "no"}); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if d := <-wait; d.Allow {
		t.Fatal("reject delivered as allow")
	}

	// Not a question.
	bash, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	if _, err := m.Answer(ctx, bash.ID, "t1", map[string]string{"x": "y"}); !errors.Is(err, ErrBadAnswer) {
		t.Fatalf("answer to Bash: %v", err)
	}
	// Stored input cut: questions cannot be shown whole, so it cannot be answered.
	big := askInput()
	big["questions"].([]any)[0].(map[string]any)["options"].([]any)[0].(map[string]any)["description"] = strings.Repeat("d", maxStored)
	cut, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: AskUserQuestion, ToolInput: big})
	if _, err := m.Answer(ctx, cut.ID, "t1", both("SQLite", "Unit")); !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("cut input: %v", err)
	}
}

func TestAnswerExpired(t *testing.T) {
	m, _, clock := newManager(time.Minute)
	rec, _ := newQuestion(t, m)
	clock.advance(time.Minute + time.Nanosecond)
	if _, err := m.Answer(ctx, rec.ID, "t1", map[string]string{"Which database?": "SQLite", "Which checks?": "Unit"}); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
}

func TestCloseAnsweredMatchesTaskActionAndTarget(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	ls, lsWait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	other, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "pwd"}})
	elsewhere, _, _ := m.Create(ctx, Request{TaskID: "t2", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})

	closed := m.CloseAnswered(ctx, "t1", "Bash", "ls", "answered in the terminal")
	if len(closed) != 1 || closed[0].ID != ls.ID || closed[0].Status != domain.ApprovalAnswered {
		t.Fatalf("closed = %+v", closed)
	}
	if d := <-lsWait; !d.Settled || d.Allow {
		t.Fatalf("waiter got %+v, want settled", d)
	}
	for _, id := range []string{other.ID, elsewhere.ID} {
		r := repo.get(id)
		if r.Status != domain.ApprovalPending {
			t.Fatalf("%s closed although it did not match", id)
		}
	}
	// Once closed, a phone decision is refused instead of reported as delivered.
	if _, err := m.Decide(ctx, Response{ID: ls.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("decide after close: %v", err)
	}
	if again := m.CloseAnswered(ctx, "t1", "Bash", "ls", "x"); len(again) != 0 {
		t.Fatal("closed twice")
	}
}

// One finished call answers one prompt: with two identical pending requests only the
// oldest is closed.
func TestCloseAnsweredClosesOnlyTheOldest(t *testing.T) {
	m, repo, clock := newManager(time.Minute)
	first, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	clock.advance(time.Millisecond)
	second, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	closed := m.CloseAnswered(ctx, "t1", "Bash", "ls", "answered in the terminal")
	if len(closed) != 1 || closed[0].ID != first.ID {
		t.Fatalf("closed = %+v, want only %s", closed, first.ID)
	}
	r := repo.get(second.ID)
	if r.Status != domain.ApprovalPending {
		t.Fatalf("second request status = %s, want pending", r.Status)
	}
}

func TestAnsweredElsewhere(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	if !m.AnsweredElsewhere(ctx, rec.ID, "gone") || m.AnsweredElsewhere(ctx, rec.ID, "gone") {
		t.Fatal("AnsweredElsewhere must close a pending request exactly once")
	}
	r := repo.get(rec.ID)
	if r.Status != domain.ApprovalAnswered {
		t.Fatalf("status = %s", r.Status)
	}
}

// questionInput builds an AskUserQuestion input with one single-select option per question.
func questionInput(texts ...string) map[string]any {
	qs := make([]any, 0, len(texts))
	for _, q := range texts {
		qs = append(qs, map[string]any{"question": q, "header": "H", "multiSelect": false,
			"options": []any{map[string]any{"label": "A"}}})
	}
	return map[string]any{"questions": qs}
}

// Answers to a question that cannot be shown whole or that Claude could not match are refused
// before anything is delivered.
func TestAnswerRejectsMalformedQuestions(t *testing.T) {
	cases := []struct {
		name    string
		input   map[string]any
		answers map[string]string
		want    error
	}{
		{"no questions", questionInput(), map[string]string{}, ErrNotReviewable},
		{"duplicate text", questionInput("Same?", "Same?"), map[string]string{"Same?": "a"}, ErrBadAnswer},
		{"blank question text", questionInput("  "), map[string]string{"  ": "a"}, ErrBadAnswer},
	}
	for _, c := range cases {
		m, _, _ := newManager(time.Minute)
		rec, wait, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: AskUserQuestion, ToolInput: c.input})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Answer(ctx, rec.ID, "t1", c.answers); !errors.Is(err, c.want) {
			t.Errorf("%s: Answer err = %v, want %v", c.name, err, c.want)
		}
		select {
		case d := <-wait:
			t.Errorf("%s: refused answer delivered: %+v", c.name, d)
		default:
		}
	}
}

// When the store refuses the close, the request stays pending with its hook still waiting, so
// a later phone decision can still reach the agent.
func TestCloseAnsweredStoreFailureLeavesHookWaiting(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	repo.setErr = errors.New("db locked")
	if closed := m.CloseAnswered(ctx, "t1", "Bash", "ls", "answered in the terminal"); len(closed) != 0 {
		t.Fatalf("closed = %+v on a failed store write", closed)
	}
	repo.setErr = nil
	select {
	case d := <-wait:
		t.Fatalf("hook signalled on a failed close: %+v", d)
	default:
	}
	if got := repo.get(rec.ID); got.Status != domain.ApprovalPending {
		t.Fatalf("status = %s, want pending", got.Status)
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); err != nil {
		t.Fatalf("decide after failed close: %v", err)
	}
	if d := <-wait; !d.Allow {
		t.Fatalf("decision = %+v, want allow", d)
	}
}
