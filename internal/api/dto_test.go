package api

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// TestMappersCopyEveryField fills every field of a domain value with a non-zero value and
// checks that no DTO field comes out empty: a field added to a DTO but not copied by its
// mapper fails here, before a golden file would notice.
func TestMappersCopyEveryField(t *testing.T) {
	cases := map[string]func() any{
		"task":         func() any { return toTaskDTONamed(filled[domain.Task](), nil) },
		"repository":   func() any { return toRepositoryDTO(filled[domain.Repository]()) },
		"session":      func() any { return toAgentSessionDTO(filled[domain.AgentSession]()) },
		"event":        func() any { return toEventDTO(filled[domain.Event]()) },
		"notification": func() any { return toNotificationDTO(filled[domain.Notification]()) },
		"approval":     func() any { return toApprovalDTO(filled[domain.ApprovalRequest]()) },
		"usage":        func() any { return toAgentUsageDTO(filled[domain.AgentUsage]()) },
		"metric":       func() any { return toHostMetricDTO(filled[domain.HostMetric]()) },
		"command":      func() any { return toCommandHistoryDTO(filled[domain.CommandHistory]()) },
		"audit":        func() any { return toAuditLogDTO(filled[domain.AuditLog]()) },
	}
	// Derived from other fields, so a filled value cannot set them all; tested on their own.
	derived := map[string]bool{"task.WorktreeLive": true}
	for name, mapped := range cases {
		dto := reflect.ValueOf(mapped())
		for i := 0; i < dto.NumField(); i++ {
			if dto.Field(i).IsZero() && !derived[name+"."+dto.Type().Field(i).Name] {
				t.Errorf("%s: %s is not copied by its mapper", name, dto.Type().Field(i).Name)
			}
		}
	}
}

func TestTaskDTOWorktreeLive(t *testing.T) {
	at := time.Now()
	cases := []struct {
		task domain.Task
		want bool
	}{
		{domain.Task{WorktreePath: "/wt/a"}, true},
		{domain.Task{WorktreePath: "/wt/a", WorktreeRemovedAt: &at}, false},
		{domain.Task{}, false},
	}
	for _, c := range cases {
		if got := toTaskDTO(c.task).WorktreeLive; got != c.want {
			t.Errorf("%+v: worktree_live %t, want %t", c.task, got, c.want)
		}
	}
}

func TestCanReply(t *testing.T) {
	waiting := domain.Task{Mode: agent.ModeInteractive, Status: domain.StatusWaitingForInput}
	cases := []struct {
		name     string
		task     domain.Task
		webInput bool
		want     bool
	}{
		{"interactive, waiting for input", waiting, true, true},
		{"web input off", waiting, false, false},
		{"headless", domain.Task{Mode: agent.ModeHeadless, Status: domain.StatusWaitingForInput}, true, false},
		{"waiting for approval", domain.Task{Mode: agent.ModeInteractive, Status: domain.StatusWaitingForApproval}, true, false},
	}
	for _, c := range cases {
		if got := canReply(c.task, c.webInput); got != c.want {
			t.Errorf("%s: %t, want %t", c.name, got, c.want)
		}
	}
}

// The hook token hash authenticates an agent's hooks: it never leaves the host.
func TestTaskDTOHidesHookToken(t *testing.T) {
	b, err := json.Marshal(toTaskDTO(domain.Task{ID: "t", HookTokenHash: "secret-hash"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret-hash") || strings.Contains(string(b), "hook_token") {
		t.Fatalf("hook token in task JSON: %s", b)
	}
}

func TestMapAllKeepsNil(t *testing.T) {
	if got := mapAll([]domain.Event(nil), toEventDTO); got != nil {
		t.Fatalf("nil list mapped to %#v", got)
	}
	if got := mapAll([]domain.Event{}, toEventDTO); got == nil || len(got) != 0 {
		t.Fatalf("empty list mapped to %#v", got)
	}
}

// filled returns a T whose every field holds a non-zero value, distinct from the other
// fields' values (booleans aside).
func filled[T any]() T {
	var v T
	n := 0
	fill(reflect.ValueOf(&v).Elem(), &n)
	return v
}

func fill(v reflect.Value, n *int) {
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString("v" + strconv.Itoa(*n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem(), n)
		v.Set(p)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0), n)
		v.Set(s)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(time.Duration(*n) * time.Minute)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			fill(v.Field(i), n)
		}
	default:
		panic("fill: unsupported kind " + v.Kind().String())
	}
}

// The agent's reply in a waiting-for-input event is masked on /events and the WebSocket,
// as it is in the Inbox; other events are sent as stored.
func TestEventPayloadMasksAgentReply(t *testing.T) {
	const p = `{"last_message":"set DB_PASSWORD=hunter22 first"}`
	if got := toEventDTO(domain.Event{Type: "agent.waiting_for_input", Payload: p}).Payload; strings.Contains(got, "hunter22") {
		t.Errorf("waiting-for-input payload not masked: %s", got)
	}
	if got := toEventDTO(domain.Event{Type: "tool.completed", Payload: p}).Payload; got != p {
		t.Errorf("other payload changed: %s", got)
	}
}
