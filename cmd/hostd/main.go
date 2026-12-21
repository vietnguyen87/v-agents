// Command hostd is the local host daemon of V-Agents, the personal AI agent control center.
//
//	hostd [serve] [--config FILE]        run the daemon (default)
//	hostd token create|list|revoke|rotate manage client tokens
//	hostd backup --out FILE               consistent copy of the database
//	hostd restore --from FILE             replace the database (daemon stopped)
//	hostd notify-test                     send a sample message to notifications.webhook_url
//	hostd --self-test FILE.json           scripted end-to-end check in a sandbox
//	hostd --screenshot FILE.png           render the dashboard from a sandbox run
//	hostd --sandbox-serve                 test sandbox for the browser suite (mock agent by default); prints {url, token, repo}
//
// Internal subcommands used inside managed tmux sessions: run-agent, hook, mock-agent.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vietnguyen87/v-agents/apps/mobile"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/app"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/notification/webhook"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/selftest"
	"github.com/vietnguyen87/v-agents/internal/session"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
)

const version = "0.1.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	// Top-level check options (used by Craft Anything and CI).
	for i, a := range args {
		if a == "--sandbox-serve" {
			if err := selftest.Serve(executable(), version, mobile.FS()); err != nil {
				fmt.Fprintln(os.Stderr, "hostd:", err)
				return 1
			}
			return 0
		}
		if (a == "--screenshot" || a == "--self-test") && i+1 < len(args) {
			exe := executable()
			var err error
			if a == "--screenshot" {
				err = selftest.Screenshot(args[i+1], exe, version, mobile.FS())
			} else {
				err = selftest.Run(args[i+1], exe, version, mobile.FS())
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "hostd:", err)
				return 1
			}
			return 0
		}
	}
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(args)
	case "token":
		return token(args)
	case "backup":
		return backup(args)
	case "restore":
		return restore(args)
	case "notify-test":
		return notifyTest(args)
	case "run-agent":
		fs := flag.NewFlagSet("run-agent", flag.ExitOnError)
		spec := fs.String("spec", "", "launch spec file")
		fs.Parse(args)
		return session.RunSpec(*spec)
	case "hook":
		return hook(args)
	case "statusline":
		return statusline(args)
	case "mock-agent":
		fs := flag.NewFlagSet("mock-agent", flag.ExitOnError)
		scenario := fs.String("scenario", "approve", "scenario")
		sid := fs.String("session", "mock", "session id")
		files := fs.String("files", "", "files the write_files scenario writes (comma-separated)")
		fs.Parse(args)
		return mock.Run(*scenario, *sid, *files)
	case "version":
		fmt.Println("hostd", version)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (serve, token, backup, restore, notify-test, version)\n", cmd)
		return 2
	}
}

func executable() string {
	exe, err := os.Executable()
	if err != nil {
		return os.Args[0]
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		return real
	}
	return exe
}

func defaultConfigPath() string { return filepath.Join(config.DefaultDataDir(), "config.yaml") }

func newLogger(cfg config.Config) (*slog.Logger, func()) {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.Logging.Level) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	var w io.Writer = os.Stderr
	closer := func() {}
	if cfg.Logging.File != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.Logging.File), 0o700); err == nil {
			if f, err := os.OpenFile(cfg.Logging.File, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
				w = io.MultiWriter(os.Stderr, f)
				closer = func() { f.Close() }
			}
		}
	}
	h := slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})
	return slog.New(security.NewRedactingHandler(h)), closer
}

func parseConfig(name string, args []string, extra func(*flag.FlagSet)) (config.Config, error) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	path := fs.String("config", defaultConfigPath(), "YAML configuration file")
	if extra != nil {
		extra(fs)
	}
	fs.Parse(args)
	return config.Load(*path)
}

func serve(args []string) int {
	cfg, err := parseConfig("serve", args, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd: configuration:", err)
		return 2
	}
	if os.Geteuid() == 0 {
		fmt.Fprintln(os.Stderr, "hostd: refusing to run as root; run it as your normal user account")
		return 2
	}
	log, closeLog := newLogger(cfg)
	defer closeLog()
	a, err := app.New(cfg, log, app.Options{HostdPath: executable(), Version: version, WebFS: mobile.FS()})
	if err != nil {
		log.Error("startup failed", "err", err)
		return 1
	}
	defer a.Close()
	if path, created, err := a.EnsureBootstrapToken(); err != nil {
		log.Error("bootstrap token", "err", err)
		return 1
	} else if created {
		log.Info("first start: a client token was written (mode 0600); paste it into the app's connection profile", "file", path)
	}
	if len(cfg.Workspace.AllowedRepositoryPaths) == 0 {
		log.Warn("no workspace.allowed_repository_paths configured: tasks cannot use any directory until you add one")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := a.Serve(ctx); err != nil {
		log.Error("hostd stopped", "err", err)
		return 1
	}
	return 0
}

// notifyTest sends one sample message so the webhook can be verified without an agent run.
func notifyTest(args []string) int {
	cfg, err := parseConfig("notify-test", args, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd: configuration:", err)
		return 2
	}
	if cfg.Notifications.WebhookURL == "" {
		fmt.Fprintln(os.Stderr, "hostd: notifications.webhook_url is not set in the configuration file")
		return 2
	}
	if err := webhook.SendTest(context.Background(), cfg.Notifications.WebhookURL, cfg.Notifications.AppURL); err != nil {
		fmt.Fprintln(os.Stderr, "hostd: test notification failed:", err)
		return 1
	}
	fmt.Println("Test notification accepted by the webhook. Check that it arrived on your phone.")
	return 0
}

func token(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: hostd token create --name NAME | list | revoke ID | rotate ID  [--config FILE]")
		return 2
	}
	sub, rest := args[0], args[1:]
	var name string
	var positional []string
	cfg, err := parseConfig("token", splitFlags(rest, &positional), func(fs *flag.FlagSet) { fs.StringVar(&name, "name", "", "client name") })
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd:", err)
		return 2
	}
	db, err := sqlite.Open(cfg.Storage.DatabasePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd:", err)
		return 1
	}
	store := security.NewTokenStore(sqlite.NewTokenRepo(db), domain.SystemClock, 0, 0)
	audit := security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, nil)
	ctx := context.Background()
	switch sub {
	case "create":
		rec, secret, err := store.Create(ctx, name)
		if err != nil {
			fmt.Fprintln(os.Stderr, "hostd:", err)
			return 1
		}
		audit.Record(ctx, "cli", "auth.token_created", rec.ID, rec.Name)
		fmt.Printf("Created token %s for %q. Copy it now; it is not shown again:\n%s\n", rec.ID[:8], rec.Name, secret)
	case "list":
		list, _ := store.List(ctx)
		for _, t := range list {
			state := "active"
			if t.RevokedAt != nil {
				state = "revoked " + t.RevokedAt.Format(time.RFC3339)
			}
			used := "never"
			if t.LastUsedAt != nil {
				used = t.LastUsedAt.Format(time.RFC3339)
			}
			fmt.Printf("%s  %-16s created %s  last used %s  %s\n", t.ID, t.Name, t.CreatedAt.Format(time.RFC3339), used, state)
		}
	case "revoke", "rotate":
		if len(positional) != 1 {
			fmt.Fprintf(os.Stderr, "usage: hostd token %s ID\n", sub)
			return 2
		}
		id := resolveTokenID(ctx, store, positional[0])
		if sub == "revoke" {
			if err := store.Revoke(ctx, id); err != nil {
				fmt.Fprintln(os.Stderr, "hostd:", err)
				return 1
			}
			audit.Record(ctx, "cli", "auth.token_revoked", id, "")
			fmt.Println("revoked", id)
		} else {
			rec, secret, err := store.Rotate(ctx, id)
			if err != nil {
				fmt.Fprintln(os.Stderr, "hostd:", err)
				return 1
			}
			audit.Record(ctx, "cli", "auth.token_rotated", id, rec.ID)
			fmt.Printf("Rotated. New token %s (old one revoked):\n%s\n", rec.ID[:8], secret)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown token command", sub)
		return 2
	}
	return 0
}

func resolveTokenID(ctx context.Context, store *security.TokenStore, prefix string) string {
	list, _ := store.List(ctx)
	for _, t := range list {
		if strings.HasPrefix(t.ID, prefix) {
			return t.ID
		}
	}
	return prefix
}

// splitFlags separates positional arguments from flags so they can come in any order.
func splitFlags(args []string, positional *[]string) []string {
	var flags []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && i+1 < len(args) {
				flags = append(flags, args[i+1])
				i++
			}
			continue
		}
		*positional = append(*positional, a)
	}
	return flags
}

func backup(args []string) int {
	var out string
	cfg, err := parseConfig("backup", args, func(fs *flag.FlagSet) { fs.StringVar(&out, "out", "", "backup file to create") })
	if err != nil || out == "" {
		fmt.Fprintln(os.Stderr, "usage: hostd backup --out FILE [--config FILE]", err)
		return 2
	}
	db, err := sqlite.Open(cfg.Storage.DatabasePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd:", err)
		return 1
	}
	if err := sqlite.Backup(db, out); err != nil {
		fmt.Fprintln(os.Stderr, "hostd: backup:", err)
		return 1
	}
	fmt.Println("backup written to", out)
	return 0
}

func restore(args []string) int {
	var from string
	cfg, err := parseConfig("restore", args, func(fs *flag.FlagSet) { fs.StringVar(&from, "from", "", "backup file") })
	if err != nil || from == "" {
		fmt.Fprintln(os.Stderr, "usage: hostd restore --from FILE [--config FILE]  (stop hostd first)", err)
		return 2
	}
	if err := sqlite.Restore(from, cfg.Storage.DatabasePath); err != nil {
		fmt.Fprintln(os.Stderr, "hostd: restore:", err)
		return 1
	}
	fmt.Println("database restored from", from, "- the previous database was kept next to it")
	return 0
}

// statusline is the status line command of hostd's Claude tasks (their settings name it): it
// sends the plan limits Claude Code passes on stdin to the daemon and prints the owner's own
// status line (--run, through /bin/sh) from the same input. It never prints a hostd error.
func statusline(args []string) int {
	fs := flag.NewFlagSet("statusline", flag.ExitOnError)
	run := fs.String("run", "", "the owner's own status line command")
	limitsFile := fs.String("limits-file", "", "outside hostd's tasks, write the plan limits to this file (<data_dir>/"+hookclient.LimitsFileName+")")
	fs.Parse(args)
	in, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	c, err := hookclient.FromEnv()
	if err != nil {
		c = nil // not in a hostd task: the limits go to --limits-file, if given
	}
	hookclient.StatusLine(in, c, *limitsFile, *run, os.Stdout, hookclient.DefaultStatusLineTimes)
	return 0
}

// hook forwards one provider hook event (stdin JSON) to the daemon. It never blocks
// the agent on failure: with no answer, the provider continues with its own flow.
func hook(args []string) int {
	fs := flag.NewFlagSet("hook", flag.ExitOnError)
	provider := fs.String("provider", "claude", "provider id")
	event := fs.String("event", "", "hook event name")
	fs.Parse(args)
	payload, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	c, err := hookclient.FromEnv()
	if err != nil {
		return 0
	}
	wait := 5 * time.Second
	if *event == "PermissionRequest" {
		wait = 2 * time.Hour // the daemon answers or expires the request itself
	}
	d, err := c.Send(*provider, *event, payload, wait)
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintln(os.Stderr, "control center hook:", err)
		}
		return 0
	}
	if *event == "PermissionRequest" && (*provider == "claude" || *provider == "codex") {
		if out := hookclient.PermissionOutput(d); out != nil {
			os.Stdout.Write(out)
		}
	}
	return 0
}
