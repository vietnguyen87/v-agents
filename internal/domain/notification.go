package domain

import "time"

// Notification is an Inbox entry projected from an event.
type Notification struct {
	ID         string
	EventSeq   int64
	EventID    string
	Type       string
	Source     string
	Severity   string
	TaskID     string
	SessionID  string
	ApprovalID string
	Message    string
	Detail     string // agent's last reply (redacted, capped) for waiting-for-input entries
	Actions    string
	ReadAt     *time.Time
	CreatedAt  time.Time
}

// PushSubscription is one device's Web Push subscription. Endpoint is a capability URL:
// it is never returned to clients or logged.
type PushSubscription struct {
	ID            string
	TokenID       string
	Endpoint      string
	P256dh        string
	Auth          string
	KeyHash       string
	CreatedAt     time.Time
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
}
