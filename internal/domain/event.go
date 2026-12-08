package domain

import "time"

// Event is a stored event. Seq is the global cursor clients resume from; SessionSeq
// orders the events of one session.
type Event struct {
	Seq        int64
	ID         string
	Type       string
	Source     string
	Severity   string
	TaskID     string
	SessionID  string
	SessionSeq int64
	Message    string
	Payload    string
	CreatedAt  time.Time
}
