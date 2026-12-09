package api

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// TestMappersCopyEveryField fills every field of a domain value with a non-zero value and
// checks that no DTO field comes out empty: a field added to a DTO but not copied by its
// mapper fails here, before a golden file would notice.
func TestMappersCopyEveryField(t *testing.T) {
	cases := map[string]func() any{
		"task":         func() any { return toTaskDTO(filled[domain.Task]()) },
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
	for name, mapped := range cases {
		dto := reflect.ValueOf(mapped())
		for i := 0; i < dto.NumField(); i++ {
			if dto.Field(i).IsZero() {
				t.Errorf("%s: %s is not copied by its mapper", name, dto.Type().Field(i).Name)
			}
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

// TestDTOJSONMatchesRows compares, field by field, the JSON of each stored row (what the
// API returned before DTOs) with the JSON of its DTO. Every field holds a distinct value,
// so a mapper that copies the wrong field or a DTO with a wrong tag fails. It lasts while
// the rows carry json tags.
func TestDTOJSONMatchesRows(t *testing.T) {
	cases := map[string]func() (row, dto any){
		"task": func() (any, any) { r := filled[storage.Task](); return r, toTaskDTO(domain.Task(r)) },
		"repository": func() (any, any) {
			r := filled[storage.Repository]()
			return r, toRepositoryDTO(domain.Repository(r))
		},
		"session": func() (any, any) {
			r := filled[storage.AgentSession]()
			return r, toAgentSessionDTO(domain.AgentSession(r))
		},
		"event": func() (any, any) { r := filled[storage.Event](); return r, toEventDTO(domain.Event(r)) },
		"notification": func() (any, any) {
			r := filled[storage.Notification]()
			return r, toNotificationDTO(domain.Notification(r))
		},
		"approval": func() (any, any) {
			r := filled[storage.ApprovalRequest]()
			return r, toApprovalDTO(domain.ApprovalRequest(r))
		},
		"usage": func() (any, any) {
			r := filled[storage.AgentUsage]()
			return r, toAgentUsageDTO(domain.AgentUsage(r))
		},
		"metric": func() (any, any) {
			r := filled[storage.HostMetric]()
			return r, toHostMetricDTO(domain.HostMetric(r))
		},
		"command": func() (any, any) {
			r := filled[storage.CommandHistory]()
			return r, toCommandHistoryDTO(domain.CommandHistory(r))
		},
		"audit": func() (any, any) {
			r := filled[storage.AuditLog]()
			return r, toAuditLogDTO(domain.AuditLog(r))
		},
	}
	for name, pair := range cases {
		row, dto := pair()
		if want, got := jsonObject(t, row), jsonObject(t, dto); !reflect.DeepEqual(want, got) {
			t.Errorf("%s: DTO JSON differs from the row's\n row: %v\n dto: %v", name, want, got)
		}
	}
}

func jsonObject(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	decodeGoldenJSON(t, b, &m)
	return m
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
