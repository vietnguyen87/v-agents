package domain

import "time"

// CheckRun is one test, build or lint command run in a task's work tree. Source says who
// produced the result: an agent's run is what its hooks or transcript reported (recorded, not
// verified: the agent could forge it); a hostd run is the repository's verify command, which
// hostd ran itself.
type CheckRun struct {
	ID           string
	TaskID       string
	Source       string // CheckSourceAgent | CheckSourceHostd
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

// Check run sources.
const (
	CheckSourceAgent = "agent"
	CheckSourceHostd = "hostd"
)
