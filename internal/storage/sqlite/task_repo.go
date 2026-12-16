package sqlite

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/task"
)

// TaskRepo implements task.Repository on the tasks table.
type TaskRepo struct{ db *gorm.DB }

func NewTaskRepo(db *gorm.DB) *TaskRepo { return &TaskRepo{db: db} }

// activeStatuses occupy an execution slot (domain.TaskStatus.Active).
var activeStatuses = []domain.TaskStatus{domain.StatusRunning, domain.StatusWaitingForInput, domain.StatusWaitingForApproval}

func (r *TaskRepo) Insert(ctx context.Context, t domain.Task) error {
	row := taskRow(t)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *TaskRepo) Get(ctx context.Context, id string) (domain.Task, error) {
	var row taskRow
	err := conn(ctx, r.db).First(&row, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Task{}, task.ErrNotFound
	}
	return domain.Task(row), err
}

func (r *TaskRepo) ByIDs(ctx context.Context, ids []string) ([]domain.Task, error) {
	return r.find(conn(ctx, r.db).Where("id IN ?", ids))
}

func (r *TaskRepo) List(ctx context.Context, f task.ListFilter) ([]domain.Task, error) {
	q := conn(ctx, r.db).Model(&taskRow{})
	if !f.IncludeArchived {
		q = q.Where("archived = ?", false)
	}
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.ActiveOnly {
		q = q.Where("status IN ?", append([]domain.TaskStatus{domain.StatusQueued}, activeStatuses...))
	}
	return r.find(q.Order("last_activity_at DESC").Limit(f.Limit))
}

func (r *TaskRepo) WithIDPrefix(ctx context.Context, prefix string, limit int) ([]domain.Task, error) {
	return r.find(conn(ctx, r.db).Where("id LIKE ?", prefix+"%").Limit(limit))
}

func (r *TaskRepo) CountByStatus(ctx context.Context) (map[domain.TaskStatus]int64, error) {
	var rows []struct {
		Status domain.TaskStatus
		N      int64
	}
	err := conn(ctx, r.db).Model(&taskRow{}).Select("status, COUNT(*) AS n").Where("archived = ?", false).
		Group("status").Scan(&rows).Error
	out := map[domain.TaskStatus]int64{}
	for _, row := range rows {
		out[row.Status] = row.N
	}
	return out, err
}

func (r *TaskRepo) CountActive(ctx context.Context) (int64, error) {
	var n int64
	err := conn(ctx, r.db).Model(&taskRow{}).Where("status IN ?", activeStatuses).Count(&n).Error
	return n, err
}

func (r *TaskRepo) CountInMainCheckout(ctx context.Context, repoPath, excludeID string) (int64, error) {
	var n int64
	err := conn(ctx, r.db).Model(&taskRow{}).
		Where("id <> ? AND repo_path = ? AND worktree_path = '' AND status IN ?", excludeID, repoPath, activeStatuses).
		Count(&n).Error
	return n, err
}

func (r *TaskRepo) OldestQueued(ctx context.Context) (domain.Task, bool, error) {
	var row taskRow
	err := conn(ctx, r.db).Where("status = ?", domain.StatusQueued).Order("created_at ASC").First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Task{}, false, nil
	}
	if err != nil {
		return domain.Task{}, false, err
	}
	return domain.Task(row), true, nil
}

func (r *TaskRepo) IdleFinished(ctx context.Context, before time.Time, limit int) ([]domain.Task, error) {
	return r.find(conn(ctx, r.db).
		Where("status IN ? AND archived = ? AND last_activity_at < ?",
			[]domain.TaskStatus{domain.StatusCompleted, domain.StatusFailed, domain.StatusCancelled}, false, before.UTC()).
		Order("last_activity_at ASC").Limit(limit))
}

func (r *TaskRepo) ApplyTransition(ctx context.Context, id string, tr domain.Transition, f task.TransitionFacts) (domain.Task, error) {
	updates := map[string]any{"status": tr.To, "status_reason": tr.Reason, "updated_at": tr.At, "last_activity_at": tr.At}
	if tr.Finished != nil {
		updates["finished_at"] = *tr.Finished
	}
	if l := f.Launch; l != nil {
		updates["session_id"] = l.SessionID
		updates["provider_session_id"] = l.ProviderSessionID
		updates["hook_token_hash"] = l.HookTokenHash
		updates["exit_code"] = nil
		updates["finished_at"] = nil
		updates["archived"] = false
		if l.BaseCommit != "" {
			updates["base_commit"] = l.BaseCommit
		}
		if l.StartedAt != nil {
			updates["started_at"] = *l.StartedAt
		}
	}
	if f.ExitCode != nil {
		updates["exit_code"] = *f.ExitCode
	}
	if f.ProviderSessionID != "" {
		updates["provider_session_id"] = f.ProviderSessionID
	}
	db := conn(ctx, r.db)
	if err := db.Model(&taskRow{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return domain.Task{}, err
	}
	var row taskRow
	if err := db.First(&row, "id = ?", id).Error; err != nil {
		return domain.Task{}, err
	}
	return domain.Task(row), nil
}

func (r *TaskRepo) SetWorktree(ctx context.Context, id, path, branch, workingDir string) error {
	return r.update(ctx, id, map[string]any{"worktree_path": path, "branch": branch, "working_dir": workingDir})
}

func (r *TaskRepo) SetWorktreeRemovedAt(ctx context.Context, id string, at *time.Time) error {
	return r.update(ctx, id, map[string]any{"worktree_removed_at": at})
}

func (r *TaskRepo) Archive(ctx context.Context, id string, worktreeRemovedAt *time.Time) error {
	updates := map[string]any{"archived": true}
	if worktreeRemovedAt != nil {
		updates["worktree_removed_at"] = *worktreeRemovedAt
	}
	return r.update(ctx, id, updates)
}

func (r *TaskRepo) Touch(ctx context.Context, id string, at time.Time) error {
	return r.update(ctx, id, map[string]any{"last_activity_at": at})
}

func (r *TaskRepo) SetProviderSessionID(ctx context.Context, id, providerSessionID string) error {
	return r.update(ctx, id, map[string]any{"provider_session_id": providerSessionID})
}

func (r *TaskRepo) update(ctx context.Context, id string, updates map[string]any) error {
	return conn(ctx, r.db).Model(&taskRow{}).Where("id = ?", id).Updates(updates).Error
}

func (r *TaskRepo) find(q *gorm.DB) ([]domain.Task, error) {
	var rows []taskRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(t taskRow) domain.Task { return domain.Task(t) }), nil
}
