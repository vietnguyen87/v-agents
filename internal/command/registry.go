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

	"gorm.io/gorm"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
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
	Name        string                        `json:"name"`
	Description string                        `json:"description"`
	Permission  string                        `json:"permission"`
	Params      []Param                       `json:"params"`
	Examples    []string                      `json:"examples"`
	Handler     func(Context) (Result, error) `json:"-"`
	// Preview describes a write action before confirmation.
	Preview func(Context) (string, error) `json:"-"`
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

// Registry holds commands and pending confirmations.
type Registry struct {
	db    *gorm.DB
	bus   *event.Bus
	audit *security.Auditor

	mu       sync.Mutex
	commands map[string]Command
	pending  map[string]pendingConfirm
}

type pendingConfirm struct {
	digest  string
	expires time.Time
}

func NewRegistry(db *gorm.DB, bus *event.Bus, audit *security.Auditor) *Registry {
	return &Registry{db: db, bus: bus, audit: audit, commands: map[string]Command{}, pending: map[string]pendingConfirm{}}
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
func (r *Registry) Execute(req ExecuteRequest, actor string) (Result, error) {
	if req.Args == nil {
		req.Args = map[string]string{}
	}
	c, err := r.Validate(req.Command, req.Args)
	if err != nil {
		r.history(req, "rejected", err.Error())
		return Result{}, err
	}
	ctx := Context{Args: req.Args, Language: req.Language, Actor: actor}
	if c.Permission == PermWrite {
		digest := digestOf(req.Command, req.Args)
		if req.ConfirmToken == "" {
			summary := c.Description
			if c.Preview != nil {
				s, err := c.Preview(ctx)
				if err != nil {
					r.history(req, "rejected", err.Error())
					return Result{}, err
				}
				summary = s
			}
			token := security.NewSecret("cfm_")
			r.mu.Lock()
			r.pending[token] = pendingConfirm{digest: digest, expires: time.Now().Add(2 * time.Minute)}
			r.mu.Unlock()
			r.history(req, "awaiting_confirmation", summary)
			return Result{Command: c.Name, Args: req.Args, NeedsConfirmation: true, ConfirmToken: token,
				Text: summary + "\n" + ctx.T("Confirm to proceed.", "Xác nhận để thực hiện.")}, nil
		}
		r.mu.Lock()
		p, ok := r.pending[req.ConfirmToken]
		delete(r.pending, req.ConfirmToken) // single use
		r.mu.Unlock()
		if !ok || p.digest != digest || time.Now().After(p.expires) {
			r.history(req, "rejected", ErrConfirmation.Error())
			return Result{}, ErrConfirmation
		}
	}
	res, err := c.Handler(ctx)
	if err != nil {
		r.history(req, "failed", err.Error())
		return Result{}, err
	}
	res.Command, res.Args = c.Name, req.Args
	r.history(req, "ok", res.Text)
	r.audit.Record(context.Background(), actor, "command."+c.Name, fmt.Sprint(req.Args), c.Permission)
	if c.Name == "doctor" {
		r.bus.Publish(context.Background(), event.Draft{Type: event.ToolCompleted, Source: "command:" + c.Name, Message: firstLine(res.Text),
			Payload: map[string]any{"command": c.Name, "args": req.Args}})
	}
	return res, nil
}

func (r *Registry) history(req ExecuteRequest, status, result string) {
	args, _ := json.Marshal(req.Args)
	if len(result) > 4000 {
		result = result[:4000]
	}
	r.db.Create(&storage.CommandHistory{Input: security.Redact(req.Input), Command: req.Command, Args: string(args),
		Status: status, Result: security.Redact(result), CreatedAt: time.Now().UTC()})
}

// History returns recent command history, newest first.
func (r *Registry) History(limit int) ([]storage.CommandHistory, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []storage.CommandHistory
	return out, r.db.Order("id DESC").Limit(limit).Find(&out).Error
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
