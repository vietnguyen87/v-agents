package domain

import "time"

// ApprovalStatus values. Only pending requests accept a decision.
type ApprovalStatus string

const (
	ApprovalPending   ApprovalStatus = "pending"
	ApprovalApproved  ApprovalStatus = "approved"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalExpired   ApprovalStatus = "expired"
	ApprovalCancelled ApprovalStatus = "cancelled"
	// ApprovalAnswered: an agent question answered from the phone, or any request the user
	// answered in the agent's own terminal prompt before the phone did.
	ApprovalAnswered ApprovalStatus = "answered"
)

// ApprovalRequest is an agent's request to run a tool, waiting for the user.
type ApprovalRequest struct {
	ID           string
	TaskID       string
	SessionID    string
	Provider     string
	Action       string
	Target       string
	Reason       string
	RiskLevel    string
	ToolInput    string
	InputCut     bool // target stored cut: not reviewable on the phone
	Status       ApprovalStatus
	DecisionNote string
	DecidedAt    *time.Time
	CreatedAt    time.Time
	ExpiresAt    time.Time
	// Derived, not stored: Target with invisible characters shown as markers, and whether
	// the whole request fits a one-line Inbox quick approve.
	TargetShown string
	InboxFit    bool
}
