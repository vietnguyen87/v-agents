// Package command is the registered command (tool) system behind the Chat tab.
// Natural language is mapped to a fixed set of commands with typed, validated
// parameters; nothing is ever executed as free-form shell. Commands that change
// state require an explicit confirmation round-trip.
package command

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
)

// Param is one typed parameter of a command.
type Param struct {
	Name        string `json:"name"`
	Type        string `json:"type"` // task_id | repo
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

// Permission levels.
const (
	PermRead  = "read"
	PermWrite = "write" // requires confirmation
)

// Result is what a command returns to the client.
type Result struct {
	Command           string            `json:"command"`
	Args              map[string]string `json:"args"`
	Text              string            `json:"text"`
	Data              any               `json:"data,omitempty"`
	NeedsConfirmation bool              `json:"needs_confirmation"`
	ConfirmToken      string            `json:"confirm_token,omitempty"`
	Navigate          *Navigate         `json:"navigate,omitempty"`
}

// Navigate asks the client to open a screen.
type Navigate struct {
	Tab       string `json:"tab"` // work | terminal
	TaskID    string `json:"task_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

// Context is passed to handlers.
type Context struct {
	Args     map[string]string
	Language string
	Actor    string
}

// T picks the English or Vietnamese string.
func (c Context) T(en, vi string) string {
	if c.Language == "vi" {
		return vi
	}
	return en
}

// Command is a registered tool: schema, permission, description and handler.
type Command struct {
	Name        string                                         `json:"name"`
	Description string                                         `json:"description"`
	Permission  string                                         `json:"permission"`
	Params      []Param                                        `json:"params"`
	Examples    []string                                       `json:"examples"`
	Handler     func(context.Context, Context) (Result, error) `json:"-"`
	// Preview describes a write action before confirmation.
	Preview func(context.Context, Context) (string, error) `json:"-"`
}

var paramPatterns = map[string]*regexp.Regexp{
	"task_id": regexp.MustCompile(`^[0-9a-f]{8}([0-9a-f-]{0,28})$`),
	"repo":    regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`),
}

var (
	ErrUnknownCommand = errors.New("unknown command")
	ErrInvalidParams  = errors.New("invalid command parameters")
	ErrConfirmation   = errors.New("confirmation token is invalid, expired or does not match this command")
)

// confirmTTL is how long a confirmation token stays valid.
const confirmTTL = 2 * time.Minute

// Registry holds commands and pending confirmations.
type Registry struct {
	history HistoryRepository
	events  Events
	audit   Auditor
	now     domain.Clock

	mu       sync.Mutex
	commands map[string]Command
	pending  map[string]pendingConfirm
}

type pendingConfirm struct {
	digest  string
	expires time.Time
}

// NewRegistry returns an empty registry. events and audit may be nil.
func NewRegistry(history HistoryRepository, events Events, audit Auditor, now domain.Clock) *Registry {
	return &Registry{history: history, events: events, audit: audit, now: now, commands: map[string]Command{},
		pending: map[string]pendingConfirm{}}
}

func (r *Registry) Register(c Command) {
	r.mu.Lock()
	r.commands[c.Name] = c
	r.mu.Unlock()
}

// List returns commands sorted by name.
func (r *Registry) List() []Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Command, 0, len(r.commands))
	for _, c := range r.commands {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Validate checks args against the command's schema.
func (r *Registry) Validate(name string, args map[string]string) (Command, error) {
	r.mu.Lock()
	c, ok := r.commands[name]
	r.mu.Unlock()
	if !ok {
		return c, fmt.Errorf("%w %q", ErrUnknownCommand, name)
	}
	known := map[string]Param{}
	for _, p := range c.Params {
		known[p.Name] = p
		v, present := args[p.Name]
		if p.Required && (!present || v == "") {
			return c, fmt.Errorf("%w: %s is required", ErrInvalidParams, p.Name)
		}
		if present && v != "" && !paramPatterns[p.Type].MatchString(v) {
			return c, fmt.Errorf("%w: %s has an invalid format", ErrInvalidParams, p.Name)
		}
	}
	for k := range args {
		if _, ok := known[k]; !ok {
			return c, fmt.Errorf("%w: unexpected parameter %s", ErrInvalidParams, k)
		}
	}
	return c, nil
}

// ExecuteRequest runs a structured command.
type ExecuteRequest struct {
	Command      string            `json:"command"`
	Args         map[string]string `json:"args"`
	ConfirmToken string            `json:"confirm_token"`
	Language     string            `json:"language"`
	Input        string            `json:"input"` // original text, for history
}

// Execute validates and runs a command. Write commands first return a
// confirmation request; the client repeats the call with the token to proceed.
// History, audit and events record what already happened, so they are written even
// when ctx is cancelled after the handler ran.
func (r *Registry) Execute(ctx context.Context, req ExecuteRequest, actor string) (Result, error) {
	rec := context.WithoutCancel(ctx)
	if req.Args == nil {
		req.Args = map[string]string{}
	}
	c, err := r.Validate(req.Command, req.Args)
	if err != nil {
		r.record(rec, req, "rejected", err.Error())
		return Result{}, err
	}
	cc := Context{Args: req.Args, Language: req.Language, Actor: actor}
	if c.Permission == PermWrite {
		digest := digestOf(req.Command, req.Args)
		if req.ConfirmToken == "" {
			summary := c.Description
			if c.Preview != nil {
				s, err := c.Preview(ctx, cc)
				if err != nil {
					r.record(rec, req, "rejected", err.Error())
					return Result{}, err
				}
				summary = s
			}
			token := security.NewSecret("cfm_")
			r.mu.Lock()
			r.pending[token] = pendingConfirm{digest: digest, expires: r.now().Add(confirmTTL)}
			r.mu.Unlock()
			r.record(rec, req, "awaiting_confirmation", summary)
			return Result{Command: c.Name, Args: req.Args, NeedsConfirmation: true, ConfirmToken: token,
				Text: summary + "\n" + cc.T("Confirm to proceed.", "Xác nhận để thực hiện.")}, nil
		}
		r.mu.Lock()
		p, ok := r.pending[req.ConfirmToken]
		delete(r.pending, req.ConfirmToken) // single use
		r.mu.Unlock()
		if !ok || p.digest != digest || r.now().After(p.expires) {
			r.record(rec, req, "rejected", ErrConfirmation.Error())
			return Result{}, ErrConfirmation
		}
	}
	res, err := c.Handler(ctx, cc)
	if err != nil {
		r.record(rec, req, "failed", err.Error())
		return Result{}, err
	}
	res.Command, res.Args = c.Name, req.Args
	r.record(rec, req, "ok", res.Text)
	if r.audit != nil {
		r.audit.Record(rec, actor, "command."+c.Name, fmt.Sprint(req.Args), c.Permission)
	}
	if c.Name == "doctor" && r.events != nil {
		r.events.Publish(rec, event.Draft{Type: event.ToolCompleted, Source: "command:" + c.Name, Message: firstLine(res.Text),
			Payload: map[string]any{"command": c.Name, "args": req.Args}})
	}
	return res, nil
}

// record stores one history entry with secrets redacted and the result cut to 4000
// bytes. A failed write never fails the command.
func (r *Registry) record(ctx context.Context, req ExecuteRequest, status, result string) {
	args, _ := json.Marshal(req.Args)
	if len(result) > 4000 {
		result = result[:4000]
	}
	_ = r.history.Insert(ctx, domain.CommandHistory{Input: security.Redact(req.Input), Command: req.Command, Args: string(args),
		Status: status, Result: security.Redact(result), CreatedAt: r.now()})
}

// History returns recent command history, newest first.
func (r *Registry) History(ctx context.Context, limit int) ([]domain.CommandHistory, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	return r.history.Recent(ctx, limit)
}

func digestOf(name string, args map[string]string) string {
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(name)
	for _, k := range keys {
		b.WriteString("\x00" + k + "=" + args[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
