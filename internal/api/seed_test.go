package api

import (
	"context"
	"slices"
	"testing"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
)

// seed stores domain values through the SQLite repositories, the way the modules write
// them.
func seed(t *testing.T, db *gorm.DB, values ...any) {
	t.Helper()
	ctx := context.Background()
	for _, v := range values {
		var err error
		switch x := v.(type) {
		case domain.Task:
			err = sqlite.NewTaskRepo(db).Insert(ctx, x)
		case domain.Repository:
			err = sqlite.NewRepositoryRepo(db).Insert(ctx, x)
		case domain.AgentSession:
			err = sqlite.NewAgentSessionRepo(db).Insert(ctx, x)
		case domain.Event:
			err = sqlite.NewEventStore(db).Append(ctx, &x)
		case domain.Notification:
			err = sqlite.NewNotificationRepo(db).Insert(ctx, x)
		case domain.ApprovalRequest:
			err = sqlite.NewApprovalRepo(db).Insert(ctx, x)
		case domain.CommandHistory:
			err = sqlite.NewCommandHistoryRepo(db).Insert(ctx, x)
		case domain.HostMetric:
			err = sqlite.NewMetricRepo(db).Insert(ctx, x)
		case domain.AgentUsage:
			err = sqlite.NewUsageRepo(db).ReplaceSession(ctx, x.TaskID, x.SessionID, []domain.AgentUsage{x})
		case domain.PushSubscription:
			err = sqlite.NewPushSubscriptionRepo(db).Save(ctx, x)
		case domain.AuditLog:
			err = sqlite.NewAuditRepo(db).Insert(ctx, x)
		case domain.CheckRun:
			_, err = sqlite.NewCheckRunRepo(db).InsertNew(ctx, x)
		case domain.ClientToken:
			err = sqlite.NewTokenRepo(db).Insert(ctx, x)
		default:
			t.Fatalf("seed: no repository for %T", v)
		}
		if err != nil {
			t.Fatalf("seed %T: %v", v, err)
		}
	}
}

// auditRows returns every audit entry, oldest first.
func auditRows(t *testing.T, db *gorm.DB) []domain.AuditLog {
	t.Helper()
	rows, err := sqlite.NewAuditRepo(db).Recent(context.Background(), 10000)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(rows)
	return rows
}
