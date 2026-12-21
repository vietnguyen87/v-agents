// Package agent defines the provider-independent adapter contract and registry.
//
// Spec mapping: StartSession/ResumeSession are Provider.Launch with or without a
// resume ID; SendInput, RequestCancellation, GetSessionStatus and StreamEvents are
// provided uniformly by the session manager (tmux) and the hook endpoint for every
// provider; GetUsage is Provider.Usage; ListCapabilities is Provider.Capabilities.
package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Modes a task can run in.
const (
	ModeInteractive = "interactive" // full TUI in a tmux PTY; the user can type into it
	ModeHeadless    = "headless"    // non-interactive run emitting structured JSON lines
)

// Capabilities states what a provider really supports. Unsupported features are false.
type Capabilities struct {
	Provider             string   `json:"provider"`
	DisplayName          string   `json:"display_name"`
	Modes                []string `json:"modes"`
	Resume               bool     `json:"resume"`
	StructuredEvents     bool     `json:"structured_events"`
	ProgrammaticApproval bool     `json:"programmatic_approval"`
	TerminalApproval     bool     `json:"terminal_approval"`
	UsageTokens          bool     `json:"usage_tokens"`
	UsageCost            bool     `json:"usage_cost"`
	// Model: a task may name the model the agent runs (passed to the CLI as given).
	Model bool `json:"model"`
	// Efforts are the reasoning-effort values a task may choose; empty: the provider takes none.
	Efforts []string `json:"efforts"`
	Notes   []string `json:"notes"`
}

// LaunchRequest is everything a provider needs to build its command line.
type LaunchRequest struct {
	TaskID          string
	Prompt          string
	WorkingDir      string
	Mode            string
	TaskDir         string // private per-task directory for generated files
	ResumeSessionID string // provider session to resume, empty for a new session
	// HookCommand returns a shell command line that forwards a provider hook event
	// for this task to the daemon.
	HookCommand func(event string) string
	// StatusLineCommand is the shell command line of hostd's status line (`hostd statusline`),
	// for agents that run a status line command; "" sets none.
	StatusLineCommand string
	ApprovalTimeout   time.Duration
	// Model and Effort are the task's choices; "" keeps the agent's own default. Each is
	// passed to the CLI as one argv element.
	Model  string
	Effort string
}

// Launch is the command the session manager runs inside a tmux pane.
type Launch struct {
	Argv              []string
	Env               map[string]string
	Headless          bool              // stdout is structured JSON lines, also copied to the log
	Files             map[string][]byte // extra files written into TaskDir before launch
	ProviderSessionID string            // known up front when the provider accepts one
}

// Usage is provider-reported consumption. Nil CostUSD means the provider gave no cost.
// InputTokens never includes cached input: that is CacheReadTokens.
type Usage struct {
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	CostUSD             *float64
	Source              string
	// SourceFile names the transcript or rollout file the counters were read from, when they
	// are cumulative for that file (a resumed session reads the same file again); "" when
	// they cover one run only.
	SourceFile string
	// ByModel splits the counters above by the model the agent named in its transcript;
	// empty when the source names none. When set, the counters are its sums.
	ByModel []ModelUsage
	// Limits are the plan-limit windows the agent reported with this reading, account-wide.
	Limits []Limit
}

// ModelUsage is one model's share of a session's usage.
type ModelUsage struct {
	Model               string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
}

// Limit is one plan-limit window as the agent reported it.
type Limit struct {
	Window        string // the agent's own name for it, such as "primary"
	UsedPercent   float64
	WindowMinutes int
	ResetsAt      time.Time
	ObservedAt    time.Time // when the agent wrote the reading
}

// TranscriptLocator is implemented by providers that can find a session's transcript
// from the provider's session id, for sessions whose transcript path no hook reported.
type TranscriptLocator interface {
	TranscriptFor(providerSessionID string) (string, bool)
}

// UsageSource points at provider artifacts that may contain usage data.
type UsageSource struct {
	LogPath        string // headless JSON-lines output
	TranscriptPath string // provider transcript reported by a hook
}

// Provider adapts one coding agent.
type Provider interface {
	ID() string
	Capabilities() Capabilities
	// Detect reports whether the agent executable is installed and its version.
	Detect() (bool, string)
	Launch(req LaunchRequest) (Launch, error)
	// Usage returns provider-reported usage, or nil when none is available.
	Usage(src UsageSource) (*Usage, error)
}

// TerminalPrompt is a screen on which the agent waits for the user before any hook runs,
// such as a startup trust question. Label is fixed provider text, safe to send in alerts.
type TerminalPrompt struct {
	Kind  string
	Label string
}

// PromptDetector is implemented by providers whose agent can stop at a startup screen
// that no hook reports. DetectPrompt looks at the visible terminal screen.
type PromptDetector interface {
	DetectPrompt(screen string) (TerminalPrompt, bool)
}

// CommandRun is one finished shell command the agent reported.
type CommandRun struct {
	Ref         string // provider id (Claude tool_use_id, Codex item id), for de-duplication
	Raw         string // raw shell text; only classified, never stored
	ExitCode    *int   // nil when unknown
	Interrupted bool
	Output      string // raw; the caller redacts and cuts it
	Duration    time.Duration
	FinishedAt  time.Time
	Cwd         string // where it ran, when the provider reports it ("" = the task's directory)
	// MatchesHook is true when the command finished just before the hook that reported it,
	// so the work tree still shows the state it ran against.
	MatchesHook bool
}

// HookCommandReader is implemented by providers whose hook payloads report shell commands
// with their exit status (PostToolUse and PostToolUseFailure).
type HookCommandReader interface {
	HookCommandRun(hookEvent string, p map[string]any) (CommandRun, bool)
}

// TranscriptCommandReader is implemented by providers whose transcript records finished
// shell commands. It reads from offset from (-1: unknown, read only the file's tail) and
// returns the runs and the offset to continue from.
type TranscriptCommandReader interface {
	TranscriptCommandRuns(path string, from int64) ([]CommandRun, int64, error)
}

// LimitReader is implemented by providers whose agent keeps its latest plan-limit reading
// on disk outside hostd's tasks, so the limits are known before any task runs. A reader
// that finds no reading, or a format it does not know, returns nil without an error.
type LimitReader interface {
	LocalLimits() ([]Limit, error)
}

// LimitFetcher is implemented by providers whose agent CLI can be asked for the account's
// current plan limits, so the limits hold even when no session ran since a reset. The CLI
// keeps its own sign-in: hostd never reads or refreshes the agent's tokens. No reading, or
// an answer in a shape it does not know, is nil without an error.
type LimitFetcher interface {
	FetchLimits(ctx context.Context) ([]Limit, error)
}

// Registry holds the configured providers.
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	detect    map[string]detection
}

type detection struct {
	ok      bool
	version string
	at      time.Time
}

func NewRegistry() *Registry {
	return &Registry{providers: map[string]Provider{}, detect: map[string]detection{}}
}

func (r *Registry) Register(p Provider) {
	r.mu.Lock()
	r.providers[p.ID()] = p
	r.mu.Unlock()
}

// Get returns a provider by ID.
func (r *Registry) Get(id string) (Provider, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[id]
	if !ok {
		return nil, fmt.Errorf("unknown agent provider %q", id)
	}
	return p, nil
}

// All returns every registered provider, sorted by ID.
func (r *Registry) All() []Provider {
	r.mu.RLock()
	ps := make([]Provider, 0, len(r.providers))
	for _, p := range r.providers {
		ps = append(ps, p)
	}
	r.mu.RUnlock()
	sort.Slice(ps, func(i, j int) bool { return ps[i].ID() < ps[j].ID() })
	return ps
}

// Status describes a provider for clients.
type Status struct {
	Capabilities
	Available bool   `json:"available"`
	Version   string `json:"version"`
}

// Detect returns cached detection (refreshed every minute).
func (r *Registry) Detect(p Provider) (bool, string) {
	r.mu.RLock()
	d, ok := r.detect[p.ID()]
	r.mu.RUnlock()
	if ok && time.Since(d.at) < time.Minute {
		return d.ok, d.version
	}
	avail, ver := p.Detect()
	r.mu.Lock()
	r.detect[p.ID()] = detection{avail, ver, time.Now()}
	r.mu.Unlock()
	return avail, ver
}

// List returns every provider with availability, sorted by ID.
func (r *Registry) List() []Status {
	ps := r.All()
	out := make([]Status, 0, len(ps))
	for _, p := range ps {
		ok, ver := r.Detect(p)
		out = append(out, Status{Capabilities: p.Capabilities(), Available: ok, Version: ver})
	}
	return out
}

// SupportsMode reports whether a provider accepts the given mode.
func SupportsMode(p Provider, mode string) bool {
	for _, m := range p.Capabilities().Modes {
		if m == mode {
			return true
		}
	}
	return false
}

// TakesEffort reports whether effort is one of the values the capabilities list.
func (c Capabilities) TakesEffort(effort string) bool {
	for _, e := range c.Efforts {
		if e == effort {
			return true
		}
	}
	return false
}

// ErrUnsupported marks a capability a provider does not offer.
var ErrUnsupported = errors.New("not supported by this provider")
