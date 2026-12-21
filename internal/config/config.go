// Package config loads the host daemon YAML configuration and applies safe defaults.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Config is the full daemon configuration. Every field has a localhost-safe default.
type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Storage   StorageConfig   `yaml:"storage"`
	Auth      AuthConfig      `yaml:"auth"`
	Workspace WorkspaceConfig `yaml:"workspace"`
	Agents    AgentsConfig    `yaml:"agents"`
	Tmux      TmuxConfig      `yaml:"tmux"`
	Resources ResourceConfig  `yaml:"resources"`
	Approvals ApprovalConfig  `yaml:"approvals"`
	Events    EventConfig     `yaml:"events"`
	Logging   LoggingConfig   `yaml:"logging"`
	Terminal  TerminalConfig  `yaml:"terminal"`
	// Notifications configures delivery outside the app (off by default).
	Notifications NotificationsConfig `yaml:"notifications"`
	Power         PowerConfig         `yaml:"power"`
}

// PowerConfig keeps the computer awake while agents work.
type PowerConfig struct {
	// KeepAwake prevents idle sleep while any task is RUNNING or waiting for the user
	// (macOS caffeinate; no effect on other systems).
	KeepAwake bool `yaml:"keep_awake"`
}

type ServerConfig struct {
	BindAddress string    `yaml:"bind_address"`
	Port        int       `yaml:"port"`
	TLS         TLSConfig `yaml:"tls"`
	// AllowRemote must be true before a non-loopback bind address is accepted.
	AllowRemote bool `yaml:"allow_remote"`
	// AllowInsecureRemote permits plain HTTP on a private address (only for use behind
	// an encrypted SSH tunnel or a trusted VPN segment). Off by default.
	AllowInsecureRemote bool `yaml:"allow_insecure_remote"`
	// HookPort is the loopback port agent hooks use when the main listener is not
	// plain-HTTP loopback (remote bind or TLS). Default: port + 1.
	HookPort int `yaml:"hook_port"`
	// AllowedOrigins lists extra browser origins allowed to call the API (CORS / WebSocket).
	AllowedOrigins []string `yaml:"allowed_origins"`
}

type TLSConfig struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

type StorageConfig struct {
	DataDir      string `yaml:"data_dir"`
	DatabasePath string `yaml:"database_path"`
}

type AuthConfig struct {
	// BootstrapTokenFile receives the first client token (mode 0600) on first start.
	BootstrapTokenFile string `yaml:"bootstrap_token_file"`
	MaxFailedAttempts  int    `yaml:"max_failed_attempts"`
	LockoutSeconds     int    `yaml:"lockout_seconds"`
}

type WorkspaceConfig struct {
	AllowedRepositoryPaths []string `yaml:"allowed_repository_paths"`
	WorktreeRoot           string   `yaml:"worktree_root"`
	// DefaultBaseRef is where a new worktree starts when the task names no start point.
	// A remote-tracking ref (origin/master) is fetched first; if the fetch fails the local
	// ref is used with an Inbox warning. Empty: the main checkout's HEAD, as before.
	DefaultBaseRef string `yaml:"default_base_ref"`
	// DefaultIsolation applies when a task does not choose: auto | worktree | none.
	DefaultIsolation string `yaml:"default_isolation"`
	// AutoArchiveAfterDays archives a finished task once it has had no activity for this
	// many days, removing its worktree only when that deletes nothing. 0 turns it off.
	AutoArchiveAfterDays int `yaml:"auto_archive_after_days"`
	// Repositories holds per-repository settings, keyed by registered repository name.
	Repositories RepositorySettingsByName `yaml:"repositories"`
}

// RepositorySettingsByName keeps decoding errors tied to the registered name.
type RepositorySettingsByName map[string]RepositorySettings

func (settings *RepositorySettingsByName) UnmarshalYAML(node *yaml.Node) error {
	var entries map[string]yaml.Node
	if err := node.Decode(&entries); err != nil {
		return err
	}
	*settings = make(RepositorySettingsByName, len(entries))
	for name, entry := range entries {
		for i := 0; i+1 < len(entry.Content); i += 2 {
			if entry.Content[i].Value == "guarded_paths" {
				paths := entry.Content[i+1]
				if paths.Kind != yaml.SequenceNode {
					return fmt.Errorf("workspace.repositories.%s.guarded_paths must be a list", name)
				}
				for _, item := range paths.Content {
					if item.ShortTag() != "!!str" {
						return fmt.Errorf("workspace.repositories.%s.guarded_paths must contain strings", name)
					}
				}
			}
		}
		var r RepositorySettings
		if err := entry.Decode(&r); err != nil {
			return fmt.Errorf("workspace.repositories.%s: %w", name, err)
		}
		(*settings)[name] = r
	}
	return nil
}

// RepositorySettings overrides workspace defaults for one registered repository.
type RepositorySettings struct {
	// Isolation replaces default_isolation for this repository (empty: no override).
	Isolation string `yaml:"isolation"`
	// BaseRef replaces default_base_ref for this repository's new worktrees when the task
	// names no start point (empty: no override). Same rules and fallbacks as default_base_ref.
	BaseRef      string           `yaml:"base_ref"`
	GuardedPaths []string         `yaml:"guarded_paths"`
	Checks       RepositoryChecks `yaml:"checks"`
	// Verify is the command hostd itself runs in a task's work tree on request
	// (POST /tasks/{id}/verify); nil: none. Only this file sets it, never a request.
	Verify *VerifyConfig `yaml:"verify"`
}

// VerifyConfig is a repository's verify command.
type VerifyConfig struct {
	// Command runs with /bin/sh -c in the task's work tree: 1-200 characters, one line.
	Command string `yaml:"command"`
	// TimeoutSeconds stops the run, killing its whole process group (0: DefaultVerifyTimeout).
	TimeoutSeconds int `yaml:"timeout_seconds"`
}

// Verify timeout bounds, in seconds.
const (
	DefaultVerifyTimeout = 600
	MinVerifyTimeout     = 10
	MaxVerifyTimeout     = 3600
)

// RepositoryChecks decodes each entry separately so YAML cannot silently skip nulls.
type RepositoryChecks []check.Rule

func (rules *RepositoryChecks) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.SequenceNode {
		return errors.New("checks must be a list")
	}
	*rules = make(RepositoryChecks, len(node.Content))
	for i, entry := range node.Content {
		var fields map[string]any
		if err := entry.Decode(&fields); err != nil {
			return fmt.Errorf("checks[%d]: %w", i, err)
		}
		command, _ := fields["command"].(string)
		kind, _ := fields["kind"].(string)
		(*rules)[i] = check.Rule{Command: command, Kind: kind}
	}
	return nil
}

// ValidIsolation reports whether v is an isolation mode tasks accept.
func ValidIsolation(v string) bool { return v == "auto" || v == "worktree" || v == "none" }

type AgentsConfig struct {
	DefaultProvider    string `yaml:"default_provider"`
	MaxConcurrentTasks int    `yaml:"max_concurrent_tasks"`
	ClaudePath         string `yaml:"claude_path"`
	CodexPath          string `yaml:"codex_path"`
	// ClaudePermissionMode is passed to Claude Code unchanged; "default" keeps Claude's own prompts.
	ClaudePermissionMode string `yaml:"claude_permission_mode"`
	// CodexApprovalPolicy is passed to Codex as approval_policy; empty keeps the user's own Codex setting.
	CodexApprovalPolicy string `yaml:"codex_approval_policy"`
	// EnableMockProvider registers the deterministic test agent.
	EnableMockProvider bool `yaml:"enable_mock_provider"`
	// StallAlertMinutes alerts once when an interactive RUNNING task has had no hook for
	// this many minutes and its screen stopped changing; 0 turns the alert off.
	StallAlertMinutes int `yaml:"stall_alert_minutes"`
	// ClaudeStatuslineCommand is the owner's own Claude Code status line command (from their
	// ~/.claude/settings.json, e.g. "node ~/.claude/statusline.cjs"). hostd's Claude tasks run
	// hostd's status line, which reports the plan limits and then prints this command's line;
	// empty shows no status line in those tasks. hostd never reads ~/.claude/settings.json.
	ClaudeStatuslineCommand string `yaml:"claude_statusline_command"`
	// PlanLimitRefreshMinutes is how often hostd asks the agents' CLIs for the account's plan
	// limits (`claude -p /usage`, `codex app-server`), so the cards hold after a reset with no
	// session since; 0 turns it off and leaves only the readings sessions leave on disk.
	PlanLimitRefreshMinutes int `yaml:"plan_limit_refresh_minutes"`
	// UsageFromAllSessions makes the agent cards sum every session the agents keep on disk
	// (Claude's transcripts, Codex's rollouts: terminal, IDE and hostd's tasks), read every
	// minute; false sums hostd's own tasks only.
	UsageFromAllSessions bool `yaml:"usage_from_all_sessions"`
}

type TmuxConfig struct {
	Path string `yaml:"path"`
	// SocketName selects the dedicated tmux server (tmux -L) for managed sessions.
	SocketName    string `yaml:"socket_name"`
	SessionPrefix string `yaml:"session_prefix"`
	Width         int    `yaml:"width"`
	Height        int    `yaml:"height"`
	HistoryLimit  int    `yaml:"history_limit"`
}

type ResourceConfig struct {
	SampleIntervalSeconds  int     `yaml:"sample_interval_seconds"`
	CPUPercentThreshold    float64 `yaml:"cpu_percent_threshold"`
	MemoryPercentThreshold float64 `yaml:"memory_percent_threshold"`
	DiskPercentThreshold   float64 `yaml:"disk_percent_threshold"`
	AlertCooldownSeconds   int     `yaml:"alert_cooldown_seconds"`
	MetricRetentionHours   int     `yaml:"metric_retention_hours"`
}

type ApprovalConfig struct {
	// TimeoutSeconds is how long a provider hook waits for a phone decision before
	// falling back to the provider's own prompt in the terminal.
	TimeoutSeconds int `yaml:"timeout_seconds"`
}

type EventConfig struct {
	RetentionDays            int `yaml:"retention_days"`
	HeartbeatIntervalSeconds int `yaml:"heartbeat_interval_seconds"`
}

type LoggingConfig struct {
	Level string `yaml:"level"`
	File  string `yaml:"file"`
}

type TerminalConfig struct {
	// WebInputEnabled lets authenticated clients send keys to managed tmux sessions.
	WebInputEnabled bool `yaml:"web_input_enabled"`
	SSHPort         int  `yaml:"ssh_port"`
}

type NotificationsConfig struct {
	// WebhookURL receives a JSON POST when an agent needs attention, finishes or fails,
	// so a chat app can alert the phone while the web app is closed. Treat it as a
	// secret: anyone holding it can post to the destination.
	WebhookURL string `yaml:"webhook_url"`
	// AppURL is the web app's address as the phone reaches it (e.g. the tailscale serve
	// URL). When set, every alert links to the task's Inbox item. Ids only; https only.
	AppURL string `yaml:"app_url"`
	// IncludeExcerpt adds up to 280 characters of the agent's last reply (secrets masked)
	// to waiting-for-input alerts. Off by default: it sends agent text to the destination.
	IncludeExcerpt bool `yaml:"include_excerpt"`
	// WebPush sends alerts straight to phones that turned them on in the Home Screen app.
	// While push reaches a device, the webhook is not used; it is the fallback.
	WebPush WebPushConfig `yaml:"web_push"`
}

type WebPushConfig struct {
	// Enabled lets phones subscribe; off by default.
	Enabled bool `yaml:"enabled"`
	// Subject is the VAPID contact (https:// or mailto:) push services see with every
	// send. Defaults to notifications.app_url.
	Subject string `yaml:"subject"`
	// IncludeExcerpt adds the agent's last reply to waiting-for-input push alerts, which
	// then show on the lock screen. Off by default; include_excerpt above is for the webhook.
	IncludeExcerpt bool `yaml:"include_excerpt"`
}

// DefaultDataDir is ~/.personal-ai-workspace, resolved at runtime (never hardcoded).
func DefaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".personal-ai-workspace"
	}
	return filepath.Join(home, ".personal-ai-workspace")
}

// Default returns a configuration that is safe for localhost development.
func Default() Config {
	dataDir := DefaultDataDir()
	return Config{
		Server:    ServerConfig{BindAddress: "127.0.0.1", Port: 8080},
		Storage:   StorageConfig{DataDir: dataDir},
		Workspace: WorkspaceConfig{DefaultBaseRef: "origin/master", DefaultIsolation: "worktree", AutoArchiveAfterDays: 7},
		Auth:      AuthConfig{MaxFailedAttempts: 10, LockoutSeconds: 300},
		Agents: AgentsConfig{
			DefaultProvider:         "claude",
			MaxConcurrentTasks:      4,
			ClaudePath:              "claude",
			CodexPath:               "codex",
			ClaudePermissionMode:    "default",
			StallAlertMinutes:       5,
			PlanLimitRefreshMinutes: 5,
			UsageFromAllSessions:    true,
		},
		Tmux:      TmuxConfig{Path: "tmux", SocketName: "personal-ai-workspace", SessionPrefix: "pa-", Width: 120, Height: 40, HistoryLimit: 10000},
		Resources: ResourceConfig{SampleIntervalSeconds: 15, CPUPercentThreshold: 90, MemoryPercentThreshold: 90, DiskPercentThreshold: 90, AlertCooldownSeconds: 600, MetricRetentionHours: 72},
		Approvals: ApprovalConfig{TimeoutSeconds: 300},
		Events:    EventConfig{RetentionDays: 30, HeartbeatIntervalSeconds: 15},
		Logging:   LoggingConfig{Level: "info"},
		Terminal:  TerminalConfig{WebInputEnabled: true, SSHPort: 22},
		Power:     PowerConfig{KeepAwake: true},
	}
}

// Load reads path (if it exists) over the defaults, fills derived paths and validates.
// A missing file is not an error: the defaults are used.
func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(raw, &cfg); err != nil {
				return cfg, fmt.Errorf("config %s: %w", path, err)
			}
		case errors.Is(err, os.ErrNotExist):
		default:
			return cfg, err
		}
	}
	cfg.fill()
	return cfg, cfg.Validate()
}

func (c *Config) fill() {
	c.Storage.DataDir = expandHome(c.Storage.DataDir)
	if c.Storage.DatabasePath == "" {
		c.Storage.DatabasePath = filepath.Join(c.Storage.DataDir, "data", "workspace.db")
	}
	c.Storage.DatabasePath = expandHome(c.Storage.DatabasePath)
	if c.Auth.BootstrapTokenFile == "" {
		c.Auth.BootstrapTokenFile = filepath.Join(c.Storage.DataDir, "bootstrap-token")
	}
	c.Auth.BootstrapTokenFile = expandHome(c.Auth.BootstrapTokenFile)
	if c.Workspace.WorktreeRoot == "" {
		c.Workspace.WorktreeRoot = filepath.Join(c.Storage.DataDir, "worktrees")
	}
	c.Workspace.WorktreeRoot = expandHome(c.Workspace.WorktreeRoot)
	for i, p := range c.Workspace.AllowedRepositoryPaths {
		c.Workspace.AllowedRepositoryPaths[i] = expandHome(p)
	}
	c.Server.TLS.CertFile = expandHome(c.Server.TLS.CertFile)
	c.Server.TLS.KeyFile = expandHome(c.Server.TLS.KeyFile)
	c.Logging.File = expandHome(c.Logging.File)
	c.Workspace.DefaultBaseRef = strings.TrimSpace(c.Workspace.DefaultBaseRef)
	for name, r := range c.Workspace.Repositories {
		r.BaseRef = strings.TrimSpace(r.BaseRef)
		if r.Verify != nil {
			v := *r.Verify
			v.Command = strings.TrimSpace(v.Command)
			if v.TimeoutSeconds == 0 {
				v.TimeoutSeconds = DefaultVerifyTimeout
			}
			r.Verify = &v
		}
		c.Workspace.Repositories[name] = r
	}
	c.Notifications.AppURL = strings.TrimRight(strings.TrimSpace(c.Notifications.AppURL), "/")
	c.Notifications.WebPush.Subject = strings.TrimSpace(c.Notifications.WebPush.Subject)
	if c.Notifications.WebPush.Subject == "" {
		c.Notifications.WebPush.Subject = c.Notifications.AppURL
	}
}

// TasksDir holds per-task launch specs, prompts and output logs.
func (c Config) TasksDir() string { return filepath.Join(c.Storage.DataDir, "tasks") }

// Addr is host:port for the HTTP listener.
func (c Config) Addr() string {
	return net.JoinHostPort(c.Server.BindAddress, fmt.Sprint(c.Server.Port))
}

// TLSEnabled reports whether both certificate files are configured.
func (c Config) TLSEnabled() bool { return c.Server.TLS.CertFile != "" && c.Server.TLS.KeyFile != "" }

// AllowedHosts lists the host names (lower case, no port) a request's Host header may
// carry: the loopback names, the bind address, and the hosts of notifications.app_url and
// server.allowed_origins. Anything else is refused, so a web page on another site cannot
// reach the daemon through DNS rebinding.
func (c Config) AllowedHosts() []string {
	hosts := []string{"localhost", "127.0.0.1", "::1"}
	if h := strings.Trim(strings.ToLower(c.Server.BindAddress), "[]"); h != "" {
		hosts = append(hosts, h)
	}
	for _, raw := range append([]string{c.Notifications.AppURL}, c.Server.AllowedOrigins...) {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" {
			hosts = append(hosts, strings.ToLower(u.Hostname()))
		}
	}
	return hosts
}

// IsLoopbackBind reports whether the listener only accepts local connections.
func (c Config) IsLoopbackBind() bool {
	h := c.Server.BindAddress
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// Validate refuses unsafe network exposure and nonsensical values.
func (c Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("server.port %d is out of range", c.Server.Port)
	}
	if !c.IsLoopbackBind() {
		if !c.Server.AllowRemote {
			return fmt.Errorf("server.bind_address %q is not loopback: set server.allow_remote: true to listen on a private network", c.Server.BindAddress)
		}
		ip := net.ParseIP(c.Server.BindAddress)
		if ip != nil && ip.IsUnspecified() {
			return errors.New("server.bind_address 0.0.0.0/:: listens on every interface (possibly public); bind to a specific LAN, VPN or Tailscale address instead")
		}
		if ip != nil && !ip.IsPrivate() && !isCGNAT(ip) && !ip.IsLinkLocalUnicast() {
			return fmt.Errorf("server.bind_address %s is a public address; refusing to expose the daemon publicly", ip)
		}
		if !c.TLSEnabled() && !c.Server.AllowInsecureRemote {
			return errors.New("remote listening requires TLS (server.tls.cert_file/key_file) or an SSH tunnel to a loopback bind; set server.allow_insecure_remote only if the network segment is already encrypted")
		}
	}
	if c.Agents.MaxConcurrentTasks < 1 {
		return errors.New("agents.max_concurrent_tasks must be at least 1")
	}
	if c.Agents.StallAlertMinutes < 0 || c.Agents.StallAlertMinutes > 1440 {
		return errors.New("agents.stall_alert_minutes must be 0 (off) to 1440")
	}
	if m := c.Agents.PlanLimitRefreshMinutes; m != 0 && (m < 2 || m > 1440) {
		return errors.New("agents.plan_limit_refresh_minutes must be 0 (off) or 2 to 1440")
	}
	if cmd := c.Agents.ClaudeStatuslineCommand; len(cmd) > 500 || strings.ContainsAny(cmd, "\r\n") {
		return errors.New("agents.claude_statusline_command must be one line of at most 500 characters")
	}
	if c.Workspace.AutoArchiveAfterDays < 0 {
		return errors.New("workspace.auto_archive_after_days must be 0 (off) or more")
	}
	if strings.TrimSpace(c.Tmux.SessionPrefix) == "" || strings.ContainsAny(c.Tmux.SessionPrefix, ":. ") {
		return errors.New("tmux.session_prefix must be non-empty and contain no ':', '.' or spaces")
	}
	if ref := c.Workspace.DefaultBaseRef; ref != "" {
		if err := validateBaseRef("workspace.default_base_ref", ref); err != nil {
			return err
		}
	}
	if !ValidIsolation(c.Workspace.DefaultIsolation) {
		return fmt.Errorf("workspace.default_isolation %q must be auto, worktree or none", c.Workspace.DefaultIsolation)
	}
	for name, r := range c.Workspace.Repositories {
		if len(r.GuardedPaths) > 20 {
			return fmt.Errorf("workspace.repositories.%s.guarded_paths allows at most 20 patterns", name)
		}
		for i, pattern := range r.GuardedPaths {
			for _, part := range strings.Split(pattern, "/") {
				if _, err := path.Match(part, ""); err != nil || part == "" || part == "." || part == ".." || strings.TrimSpace(pattern) == "" {
					return fmt.Errorf("workspace.repositories.%s.guarded_paths[%d]: invalid glob %q", name, i, pattern)
				}
			}
		}
		if len(r.Checks) > 10 {
			return fmt.Errorf("workspace.repositories.%s.checks allows at most 10 entries", name)
		}
		for i, rule := range r.Checks {
			if strings.TrimSpace(strings.TrimPrefix(rule.Command, "./")) == "" || utf8.RuneCountInString(rule.Command) > 200 {
				return fmt.Errorf("workspace.repositories.%s.checks[%d].command must be nonempty and at most 200 characters", name, i)
			}
			switch rule.Kind {
			case check.KindTest, check.KindBuild, check.KindLint:
			default:
				return fmt.Errorf("workspace.repositories.%s.checks[%d].kind must be test, build or lint", name, i)
			}
		}
		if v := r.Verify; v != nil {
			if v.Command == "" || utf8.RuneCountInString(v.Command) > 200 || strings.IndexFunc(v.Command, unicode.IsControl) >= 0 {
				return fmt.Errorf("workspace.repositories.%s.verify.command must be one line of 1 to 200 characters", name)
			}
			if v.TimeoutSeconds < MinVerifyTimeout || v.TimeoutSeconds > MaxVerifyTimeout {
				return fmt.Errorf("workspace.repositories.%s.verify.timeout_seconds must be %d to %d", name, MinVerifyTimeout, MaxVerifyTimeout)
			}
		}
		if r.Isolation != "" && !ValidIsolation(r.Isolation) {
			return fmt.Errorf("workspace.repositories.%s.isolation %q must be auto, worktree or none", name, r.Isolation)
		}
		if r.BaseRef != "" {
			if err := validateBaseRef("workspace.repositories."+name+".base_ref", r.BaseRef); err != nil {
				return err
			}
		}
	}
	if raw := c.Notifications.WebhookURL; raw != "" {
		// The URL is a secret, so errors describe the problem without echoing it.
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return errors.New("notifications.webhook_url must be an https:// URL")
		}
	}
	if raw := c.Notifications.AppURL; raw != "" {
		// Alerts append the Inbox route themselves, so only scheme and host are accepted.
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || strings.ContainsAny(raw, "?#") {
			return errors.New("notifications.app_url must be https://host[:port] with no path, query or fragment")
		}
	}
	if sub := c.Notifications.WebPush.Subject; sub != "" {
		u, err := url.Parse(sub)
		okHTTPS := err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
		okMail := err == nil && u.Scheme == "mailto" && strings.Contains(u.Opaque, "@")
		if !okHTTPS && !okMail {
			return errors.New("notifications.web_push.subject must be an https:// URL or a mailto: address")
		}
	} else if c.Notifications.WebPush.Enabled {
		return errors.New("notifications.web_push.enabled needs notifications.app_url or notifications.web_push.subject")
	}
	switch c.Agents.CodexApprovalPolicy {
	case "", "on-request", "on-failure", "never": // values accepted by codex-cli 0.172.0
	default:
		return fmt.Errorf("agents.codex_approval_policy %q must be empty, on-request, on-failure or never", c.Agents.CodexApprovalPolicy)
	}
	if c.Approvals.TimeoutSeconds < 5 {
		return errors.New("approvals.timeout_seconds must be at least 5")
	}
	// The hook process (hostd hook) waits up to 2 hours for the daemon; a longer window would
	// let it give up first, which the daemon reads as the agent having stopped waiting.
	if c.Approvals.TimeoutSeconds > 7000 {
		return errors.New("approvals.timeout_seconds must be at most 7000")
	}
	return nil
}

// validateBaseRef applies the start point rules to the setting named key: a plain revision
// (domain.ValidateRef), and not <remote>/HEAD, which can keep pointing at a branch the
// remote no longer uses as its default.
func validateBaseRef(key, ref string) error {
	if err := domain.ValidateRef(ref); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if strings.HasSuffix(ref, "/HEAD") {
		return fmt.Errorf("%s %q may point to a stale branch: name the branch (e.g. origin/master)", key, ref)
	}
	return nil
}

// isCGNAT reports 100.64.0.0/10, the range Tailscale assigns.
func isCGNAT(ip net.IP) bool {
	_, n, _ := net.ParseCIDR("100.64.0.0/10")
	return n.Contains(ip)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// Seconds converts an integer seconds setting to a Duration.
func Seconds(n int) time.Duration { return time.Duration(n) * time.Second }
