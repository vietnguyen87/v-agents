package task

import "context"

// Inbox is the part of the notification Inbox that task uses.
type Inbox interface {
	// MarkWaitingInputRead marks the task's unread waiting-for-input entries read.
	MarkWaitingInputRead(ctx context.Context, taskID string) error
}
