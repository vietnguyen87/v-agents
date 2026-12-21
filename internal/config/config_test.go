package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultsAreLocalhostOnly(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.BindAddress != "127.0.0.1" || cfg.Server.Port != 8080 || !cfg.IsLoopbackBind() {
		t.Fatalf("default bind = %s, want 127.0.0.1:8080", cfg.Addr())
	}
	if !strings.HasSuffix(cfg.Storage.DatabasePath, filepath.Join("data", "workspace.db")) {
		t.Fatalf("database path %s", cfg.Storage.DatabasePath)
	}
}

func TestRemoteExposureRules(t *testing.T) {
	cases := []struct {
		name, yaml, wantErr string
	}{
		{"lan without opt-in", "server: {bind_address: 192.168.1.10}", "allow_remote"},
		{"all interfaces", "server: {bind_address: 0.0.0.0, allow_remote: true}", "every interface"},
		{"public address", "server: {bind_address: 8.8.8.8, allow_remote: true, allow_insecure_remote: true}", "public"},
		{"lan without tls", "server: {bind_address: 192.168.1.10, allow_remote: true}", "TLS"},
		{"lan with tls", "server: {bind_address: 192.168.1.10, allow_remote: true, tls: {cert_file: c, key_file: k}}", ""},
		{"tailscale cgnat with tls", "server: {bind_address: 100.101.102.103, allow_remote: true, tls: {cert_file: c, key_file: k}}", ""},
		{"bad prefix", "tmux: {session_prefix: 'a:b'}", "session_prefix"},
		{"webhook over http", "notifications: {webhook_url: 'http://example.com/hook'}", "https"},
		{"webhook not a url", "notifications: {webhook_url: 'teams'}", "https"},
		{"webhook over https", "notifications: {webhook_url: 'https://example.com/hook?sig=1'}", ""},
		{"app url over https", "notifications: {app_url: 'https://v-agents.tail1.ts.net/'}", ""},
		{"app url with port", "notifications: {app_url: 'https://v-agents.tail1.ts.net:8443'}", ""},
		{"app url over http", "notifications: {app_url: 'http://v-agents.tail1.ts.net'}", "app_url"},
		{"app url with path", "notifications: {app_url: 'https://host/app'}", "app_url"},
		{"app url with fragment", "notifications: {app_url: 'https://host/#tab=inbox'}", "app_url"},
		{"app url with query", "notifications: {app_url: 'https://host?x=1'}", "app_url"},
		{"app url with credentials", "notifications: {app_url: 'https://u:p@host'}", "app_url"},
		{"push without subject", "notifications: {web_push: {enabled: true}}", "web_push.enabled"},
		{"push subject from app url", "notifications: {app_url: 'https://host.ts.net', web_push: {enabled: true}}", ""},
		{"push mailto subject", "notifications: {web_push: {enabled: true, subject: 'mailto:me@example.com'}}", ""},
		{"push http subject", "notifications: {web_push: {enabled: true, subject: 'http://host'}}", "web_push.subject"},
		{"push bad mailto", "notifications: {web_push: {subject: 'mailto:nobody'}}", "web_push.subject"},
		{"codex approval policy", "agents: {codex_approval_policy: on-request}", ""},
		{"codex approval policy removed in codex", "agents: {codex_approval_policy: untrusted}", "codex_approval_policy"},
		{"base ref branch", "workspace: {default_base_ref: origin/main}", ""},
		{"base ref off", "workspace: {default_base_ref: ''}", ""},
		{"base ref option", "workspace: {default_base_ref: '--upload-pack=x'}", "default_base_ref"},
		{"base ref with space", "workspace: {default_base_ref: 'a b'}", "default_base_ref"},
		{"base ref remote HEAD", "workspace: {default_base_ref: origin/HEAD}", "default_base_ref"},
		{"isolation none", "workspace: {default_isolation: none}", ""},
		{"isolation unknown", "workspace: {default_isolation: always}", "default_isolation"},
		{"repo isolation", "workspace: {repositories: {my-app: {isolation: auto}}}", ""},
		{"auto-archive off", "workspace: {auto_archive_after_days: 0}", ""},
		{"auto-archive negative", "workspace: {auto_archive_after_days: -1}", "auto_archive_after_days"},
		{"repo isolation unknown", "workspace: {repositories: {my-app: {isolation: sometimes}}}", "repositories.my-app.isolation"},
		{"approval window within the hook wait", "approvals: {timeout_seconds: 7000}", ""},
		{"approval window longer than the hook wait", "approvals: {timeout_seconds: 7201}", "at most 7000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.yaml")
			os.WriteFile(p, []byte(c.yaml), 0o600)
			_, err := Load(p)
			if c.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("error = %v, want containing %q", err, c.wantErr)
			}
		})
	}
}

func TestAppURLTrailingSlashTrimmed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("notifications: {app_url: 'https://v-agents.tail1.ts.net/', include_excerpt: true}"), 0o600)
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notifications.AppURL != "https://v-agents.tail1.ts.net" || !cfg.Notifications.IncludeExcerpt {
		t.Fatalf("notifications = %+v", cfg.Notifications)
	}
	if d := Default(); d.Notifications.IncludeExcerpt || d.Notifications.AppURL != "" {
		t.Fatal("app_url and include_excerpt must be off by default")
	}
	if cfg.Notifications.WebPush.Subject != "https://v-agents.tail1.ts.net" {
		t.Fatalf("push subject = %q, want the app url", cfg.Notifications.WebPush.Subject)
	}
	if d := Default(); d.Notifications.WebPush.Enabled || d.Notifications.WebPush.IncludeExcerpt {
		t.Fatal("web push and its excerpt must be off by default")
	}
}

func TestWorkspaceStartPointDefaults(t *testing.T) {
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Workspace.DefaultBaseRef != "origin/master" || cfg.Workspace.DefaultIsolation != "worktree" {
		t.Fatalf("defaults: base ref %q, isolation %q", cfg.Workspace.DefaultBaseRef, cfg.Workspace.DefaultIsolation)
	}
	if cfg.Workspace.AutoArchiveAfterDays != 7 {
		t.Fatalf("auto-archive default %d days, want 7", cfg.Workspace.AutoArchiveAfterDays)
	}
	// A config that sets 0 turns it off instead of falling back to the default.
	p := filepath.Join(t.TempDir(), "c.yaml")
	os.WriteFile(p, []byte("workspace: {auto_archive_after_days: 0}"), 0o600)
	if cfg, err := Load(p); err != nil || cfg.Workspace.AutoArchiveAfterDays != 0 {
		t.Fatalf("explicit 0: %d %v", cfg.Workspace.AutoArchiveAfterDays, err)
	}
}

func TestStallAlertMinutes(t *testing.T) {
	cfg, err := Load("")
	if err != nil || cfg.Agents.StallAlertMinutes != 5 {
		t.Fatalf("default %d %v, want 5", cfg.Agents.StallAlertMinutes, err)
	}
	dir := t.TempDir()
	for _, c := range []struct {
		yaml string
		want int
		ok   bool
	}{
		{"agents: {stall_alert_minutes: 0}", 0, true}, // 0 turns it off, not back to the default
		{"agents: {stall_alert_minutes: 12}", 12, true},
		{"agents: {stall_alert_minutes: -1}", 0, false},
		{"agents: {stall_alert_minutes: 1441}", 0, false},
	} {
		p := filepath.Join(dir, "c.yaml")
		os.WriteFile(p, []byte(c.yaml), 0o600)
		cfg, err := Load(p)
		if (err == nil) != c.ok || (c.ok && cfg.Agents.StallAlertMinutes != c.want) {
			t.Fatalf("%s: %d %v", c.yaml, cfg.Agents.StallAlertMinutes, err)
		}
	}
}

func TestAllowedHosts(t *testing.T) {
	c := Config{}
	c.Server.BindAddress = "100.101.102.103"
	c.Server.AllowedOrigins = []string{"https://Dev.Example:8443", "not a url"}
	c.Notifications.AppURL = "https://v-agents.tail1.ts.net"
	got := strings.Join(c.AllowedHosts(), ",")
	want := "localhost,127.0.0.1,::1,100.101.102.103,v-agents.tail1.ts.net,dev.example"
	if got != want {
		t.Fatalf("AllowedHosts = %s, want %s", got, want)
	}
}

func TestRepositoryBaseRef(t *testing.T) {
	load := func(yaml string) (Config, error) {
		p := filepath.Join(t.TempDir(), "c.yaml")
		os.WriteFile(p, []byte(yaml), 0o600)
		return Load(p)
	}
	cfg, err := load("workspace: {repositories: {my-app: {base_ref: ' origin/main ', isolation: worktree}, other: {isolation: none}}}")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Workspace.Repositories["my-app"]; got.BaseRef != "origin/main" || got.Isolation != "worktree" {
		t.Fatalf("my-app = %+v, want base_ref origin/main (trimmed) next to isolation", got)
	}
	if got := cfg.Workspace.Repositories["other"].BaseRef; got != "" {
		t.Fatalf("no base_ref must stay empty (no override), got %q", got)
	}
	if cfg.Workspace.DefaultBaseRef != "origin/master" {
		t.Fatalf("a repository's base_ref must not change the default: %q", cfg.Workspace.DefaultBaseRef)
	}
	// Refused with the rules of default_base_ref, and the error names the repository.
	for _, bad := range []string{"'--upload-pack=x'", "'a b'", "origin/HEAD", "'" + strings.Repeat("a", 201) + "'"} {
		_, err := load("workspace: {repositories: {my-app: {base_ref: " + bad + "}}}")
		if err == nil || !strings.Contains(err.Error(), "workspace.repositories.my-app.base_ref") {
			t.Errorf("base_ref %s: error = %v, want one naming workspace.repositories.my-app.base_ref", bad, err)
		}
	}
}

func TestRepositoryChecks(t *testing.T) {
	load := func(checks string) (Config, error) {
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, []byte("workspace:\n  repositories:\n    my-app:\n      checks: "+checks+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return Load(p)
	}
	entries := func(n int) string {
		return "[" + strings.Repeat("{command: "+strings.Repeat("é", 200)+", kind: build}, ", n) + "]"
	}
	cfg, err := load(entries(10))
	if err != nil || len(cfg.Workspace.Repositories["my-app"].Checks) != 10 {
		t.Fatalf("at limits: %v", err)
	}
	for _, s := range []string{entries(11), "[{command: " + strings.Repeat("x", 201) + ", kind: test}]", "[{kind: test}]", "[{command: gate, kind: other}]", "[gate]", "[{command: [], kind: lint}]", "[null]"} {
		if _, err := load(s); err == nil || !strings.Contains(err.Error(), "my-app") {
			t.Errorf("invalid checks: %v", err)
		}
	}
}

// agents.claude_statusline_command is empty by default and must be one line of at most 500
// characters: it is written into each Claude task's settings as a shell command.
func TestClaudeStatuslineCommand(t *testing.T) {
	cfg, err := Load("")
	if err != nil || cfg.Agents.ClaudeStatuslineCommand != "" {
		t.Fatalf("default %q %v, want empty", cfg.Agents.ClaudeStatuslineCommand, err)
	}
	dir := t.TempDir()
	for _, c := range []struct {
		yaml string
		want string
		ok   bool
	}{
		{`agents: {claude_statusline_command: "node ~/.claude/statusline.cjs"}`, "node ~/.claude/statusline.cjs", true},
		{`agents: {claude_statusline_command: "a\nb"}`, "", false},
		{`agents: {claude_statusline_command: "` + strings.Repeat("x", 501) + `"}`, "", false},
	} {
		p := filepath.Join(dir, "c.yaml")
		os.WriteFile(p, []byte(c.yaml), 0o600)
		cfg, err := Load(p)
		if (err == nil) != c.ok || (c.ok && cfg.Agents.ClaudeStatuslineCommand != c.want) {
			t.Fatalf("%s: %q %v", c.yaml, cfg.Agents.ClaudeStatuslineCommand, err)
		}
	}
}

// agents.plan_limit_refresh_minutes is 5 by default; 0 turns it off, and anything else must
// be 2 to 1440 (Claude Code keeps its usage for a few minutes, so a shorter period asks for
// nothing new).
func TestPlanLimitRefreshMinutes(t *testing.T) {
	cfg, err := Load("")
	if err != nil || cfg.Agents.PlanLimitRefreshMinutes != 5 || !cfg.Agents.UsageFromAllSessions {
		t.Fatalf("default %d %v %v, want 5 and usage from all sessions", cfg.Agents.PlanLimitRefreshMinutes, cfg.Agents.UsageFromAllSessions, err)
	}
	dir := t.TempDir()
	for _, c := range []struct {
		yaml string
		want int
		ok   bool
	}{
		{`agents: {plan_limit_refresh_minutes: 0}`, 0, true},
		{`agents: {plan_limit_refresh_minutes: 15}`, 15, true},
		{`agents: {plan_limit_refresh_minutes: 1}`, 0, false},
		{`agents: {plan_limit_refresh_minutes: -1}`, 0, false},
		{`agents: {plan_limit_refresh_minutes: 1441}`, 0, false},
	} {
		p := filepath.Join(dir, "c.yaml")
		os.WriteFile(p, []byte(c.yaml), 0o600)
		cfg, err := Load(p)
		if (err == nil) != c.ok || (c.ok && cfg.Agents.PlanLimitRefreshMinutes != c.want) {
			t.Fatalf("%s: %d %v", c.yaml, cfg.Agents.PlanLimitRefreshMinutes, err)
		}
	}
}
