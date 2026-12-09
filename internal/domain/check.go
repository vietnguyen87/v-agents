package domain

import "time"

// CheckRun is one test, build or lint command an agent ran, as its hooks or transcript
// reported it. Results are recorded, not verified: the agent could forge them.
type CheckRun struct {
	ID           string
	TaskID       string
	SessionID    string
	Provider     string
	Ref          string
	Kind         string
	CheckText    string
	Result       string
	ExitCode     *int
	OutputTail   string
	DurationMs   int64
	RecordedHead string
	Fingerprint  string
	ObservedAt   time.Time
	CreatedAt    time.Time
}

// Check run results.
const (
	CheckPass        = "pass"
	CheckFail        = "fail"
	CheckUnknown     = "unknown"
	CheckInterrupted = "interrupted"
)
