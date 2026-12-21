// Package app is the composition root: it builds every module from the
// configuration and runs the daemon's listeners and background loops in one process.
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/claude"
	"github.com/vietnguyen87/v-agents/internal/agent/codex"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/checkexec"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/notification/webhook"
	"github.com/vietnguyen87/v-agents/internal/notification/webpush"
	"github.com/vietnguyen87/v-agents/internal/power"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/session"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/sysmetrics"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// App holds every module of the running daemon.
type App struct {
	Cfg       config.Config
	Log       *slog.Logger
	DB        *gorm.DB
	Tx        domain.TxRunner // one write transaction per use case, carried in ctx
	Clock     domain.Clock
	Tokens    *security.TokenStore
	Audit     *security.Auditor
	Bus       *event.Bus
	Inbox     *notification.Inbox
	Alerts    *notification.Alerts // nil unless the webhook or web push is configured
	PushSubs  *notification.Subscriptions
	WebPush   *webpush.WebPush // nil unless notifications.web_push.enabled
	Approvals *approval.Manager
	Tasks     *task.Manager
	Providers *agent.Registry
	Workspace *workspace.Manager
	Monitor   *resource.Monitor
	Usage     *usage.Tracker
	Commands  *command.Registry
	Tmux      *session.Tmux
	Power     *power.Keeper
	Handler   http.Handler
	StartedAt time.Time
	Version   string
}

// Options are runtime inputs that do not come from the config file.
type Options struct {
	HostdPath string // absolute path of the hostd executable (launcher + hook forwarder)
	Version   string
	WebFS     fs.FS
}

// New opens the database and builds all modules. It does not start listeners.
func New(cfg config.Config, log *slog.Logger, opt Options) (*App, error) {
	if err := os.MkdirAll(cfg.Storage.DataDir, 0o700); err != nil {
		return nil, err
	}
	db, err := sqlite.Open(cfg.Storage.DatabasePath)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	a := &App{Cfg: cfg, Log: log, DB: db, Tx: sqlite.NewTxRunner(db), Clock: domain.SystemClock, Version: opt.Version}
	a.StartedAt = a.Clock()
	a.Tokens = security.NewTokenStore(sqlite.NewTokenRepo(db), a.Clock, cfg.Auth.MaxFailedAttempts, config.Seconds(cfg.Auth.LockoutSeconds))
	a.Audit = security.NewAuditor(sqlite.NewAuditRepo(db), a.Clock, log)
	a.Bus = event.NewBus(sqlite.NewEventStore(db), a.Tx, a.Clock, log)
	a.Inbox = notification.NewInbox(sqlite.NewNotificationRepo(db), a.Clock, log)
	a.Bus.AddProjector(a.Inbox.Project)
	a.Approvals = approval.NewManager(sqlite.NewApprovalRepo(db), a.Clock, config.Seconds(cfg.Approvals.TimeoutSeconds), log)
	a.Usage = usage.NewTracker(sqlite.NewUsageRepo(db), sqlite.NewLimitRepo(db), a.Clock)
	// New plan-limit numbers redraw the phone's agent cards; the event says nothing else.
	a.Usage.OnLimitsChanged(func(ctx context.Context, provider string) {
		_, _ = a.Bus.Publish(ctx, event.Draft{Type: event.UsageUpdated, Source: provider, Message: provider + " plan limits updated"})
	})
	a.Tmux = &session.Tmux{Path: cfg.Tmux.Path, Socket: cfg.Tmux.SocketName, Width: cfg.Tmux.Width, Height: cfg.Tmux.Height, HistoryLimit: cfg.Tmux.HistoryLimit}

	guard := security.NewPathGuard(cfg.Workspace.AllowedRepositoryPaths)
	if err := os.MkdirAll(cfg.Workspace.WorktreeRoot, 0o700); err == nil {
		guard.AddRoot(cfg.Workspace.WorktreeRoot)
	}
	a.Workspace = workspace.NewManager(sqlite.NewRepositoryRepo(db), guard, gitexec.New(), cfg.Workspace.WorktreeRoot)

	a.Providers = agent.NewRegistry()
	a.Providers.Register(&claude.Provider{Path: cfg.Agents.ClaudePath, PermissionMode: cfg.Agents.ClaudePermissionMode,
		StatusLineFile: filepath.Join(cfg.Storage.DataDir, hookclient.LimitsFileName),
		UsageProbeDir:  filepath.Join(cfg.Storage.DataDir, "usage-probe")})
	a.Providers.Register(&codex.Provider{Path: cfg.Agents.CodexPath, ApprovalPolicy: cfg.Agents.CodexApprovalPolicy})
	if cfg.Agents.EnableMockProvider {
		a.Providers.Register(&mock.Provider{HostdPath: opt.HostdPath})
	}

	a.Monitor = resource.NewMonitor(sqlite.NewMetricRepo(db), sysmetrics.Sampler{}, a.Bus, a.Clock, log, cfg.Storage.DataDir,
		resource.Thresholds{CPU: cfg.Resources.CPUPercentThreshold, Memory: cfg.Resources.MemoryPercentThreshold, Disk: cfg.Resources.DiskPercentThreshold},
		config.Seconds(max(cfg.Resources.SampleIntervalSeconds, 2)), config.Seconds(cfg.Resources.AlertCooldownSeconds),
		time.Duration(max(cfg.Resources.MetricRetentionHours, 1))*time.Hour)

	repoIso, repoBase, repoChecks, repoGuards := repoSettings(cfg, a.Workspace, log)
	a.Tasks = task.NewManager(task.Deps{
		Tasks: sqlite.NewTaskRepo(db), Sessions: sqlite.NewAgentSessionRepo(db), Checks: sqlite.NewCheckRunRepo(db), CheckRunner: checkexec.New(),
		Tx: a.Tx, Now: a.Clock, Runner: a.Tmux, Workspace: a.Workspace, Providers: a.Providers, Approvals: a.Approvals,
		Events: a.Bus, Audit: a.Audit, Usage: a.Usage, Inbox: a.Inbox, Log: log,
	}, task.Options{
		MaxConcurrent: cfg.Agents.MaxConcurrentTasks, TasksDir: cfg.TasksDir(), SessionPrefix: cfg.Tmux.SessionPrefix,
		HostdPath: opt.HostdPath, HookURL: a.HookURL(), DefaultProvider: cfg.Agents.DefaultProvider,
		DefaultBaseRef: cfg.Workspace.DefaultBaseRef, DefaultIsolation: cfg.Workspace.DefaultIsolation,
		RepoIsolation: repoIso, RepoBaseRef: repoBase, RepoChecks: repoChecks, RepoGuardedPaths: repoGuards, RepoVerify: repoVerify(cfg),
		AutoArchiveAfter:        time.Duration(cfg.Workspace.AutoArchiveAfterDays) * 24 * time.Hour,
		StallAfter:              time.Duration(cfg.Agents.StallAlertMinutes) * time.Minute,
		ClaudeStatuslineCommand: cfg.Agents.ClaudeStatuslineCommand,
	})
	a.Monitor.SetCounter(a.Tasks)
	a.PushSubs = notification.NewSubscriptions(sqlite.NewPushSubscriptionRepo(db), a.Tx, a.Clock)
	ctx := context.Background()
	if wp := cfg.Notifications.WebPush; wp.Enabled {
		key, err := webpush.LoadOrCreateKey(ctx, sqlite.NewVAPIDKeyRepo(db))
		if err != nil {
			return nil, err
		}
		unread := func() int64 { return a.Inbox.UnreadCount(context.Background()) }
		a.WebPush = webpush.New(key, wp.Subject, wp.IncludeExcerpt, a.PushSubs, unread, log)
		// Rows from revoked tokens or another VAPID key (e.g. a restored database) can never work.
		if err := a.PushSubs.Prune(ctx, a.WebPush.KeyHash()); err != nil {
			log.Warn("web push: pruning subscriptions failed", "err", err)
		}
	}
	// Push to the user's phones first; the Teams webhook only when push reached no device.
	var senders []notification.Sender
	if a.WebPush != nil {
		senders = append(senders, a.WebPush)
	}
	if cfg.Notifications.WebhookURL != "" {
		senders = append(senders, webhook.New(cfg.Notifications.WebhookURL, cfg.Notifications.IncludeExcerpt))
	}
	if len(senders) > 0 {
		a.Alerts = notification.NewAlerts(a.Bus, func(id string) string {
			t, _ := a.Tasks.Get(context.Background(), id)
			return t.Title
		}, notification.PushOptions{
			AppURL: cfg.Notifications.AppURL,
			// Compose the excerpt only when a destination may carry it.
			IncludeExcerpt: cfg.Notifications.IncludeExcerpt || (a.WebPush != nil && cfg.Notifications.WebPush.IncludeExcerpt),
		}, senders, log)
	}

	a.Commands = command.NewRegistry(sqlite.NewCommandHistoryRepo(db), a.Bus, a.Audit, a.Clock)
	command.RegisterBuiltins(a.Commands, command.Deps{Tasks: a.Tasks, Usage: a.Usage, Monitor: a.Monitor, Workspace: a.Workspace})

	a.Power = power.NewKeeper(log)
	deps := api.Deps{
		Config: cfg, Log: log, Tokens: a.Tokens, Audit: a.Audit, Bus: a.Bus, Inbox: a.Inbox, Approvals: a.Approvals,
		Tasks: a.Tasks, Providers: a.Providers, Workspace: a.Workspace, Monitor: a.Monitor, Usage: a.Usage,
		Commands: a.Commands, Tmux: a.Tmux, Host: sysmetrics.HostInfo{}, WebFS: opt.WebFS, Version: opt.Version,
		StartedAt: a.StartedAt, AckStore: a.storeAck, Power: a.Power, PushSubs: a.PushSubs,
	}
	if a.WebPush != nil { // a nil *WebPush in the interface would not compare equal to nil
		deps.Push = a.WebPush
	}
	a.Handler = api.NewRouter(deps)
	return a, nil
}

// storeAck remembers a client's acknowledged cursor in application_settings.
func (a *App) storeAck(clientID string, seq int64) {
	_ = sqlite.NewAckRepo(a.DB).Save(context.Background(), clientID, seq)
}

// hooksOnMain reports whether provider hooks can use the main listener.
func (a *App) hooksOnMain() bool { return a.Cfg.IsLoopbackBind() && !a.Cfg.TLSEnabled() }

// HookAddr is the loopback address agent hooks post to.
func (a *App) HookAddr() string {
	if a.hooksOnMain() {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(a.Cfg.Server.Port))
	}
	p := a.Cfg.Server.HookPort
	if p == 0 {
		p = a.Cfg.Server.Port + 1
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(p))
}

// HookURL is the base URL given to agent processes.
func (a *App) HookURL() string { return "http://" + a.HookAddr() }

// EnsureBootstrapToken creates the first client token when none exists and writes
// it to the bootstrap file (0600). The token itself is never logged.
func (a *App) EnsureBootstrapToken() (path string, created bool, err error) {
	ctx := context.Background()
	if a.Tokens.Count(ctx) > 0 {
		return a.Cfg.Auth.BootstrapTokenFile, false, nil
	}
	_, secret, err := a.Tokens.Create(ctx, "bootstrap")
	if err != nil {
		return "", false, err
	}
	path = a.Cfg.Auth.BootstrapTokenFile
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", false, err
	}
	if err := os.WriteFile(path, []byte(secret+"\n"), 0o600); err != nil {
		return "", false, err
	}
	a.Audit.Record(ctx, "hostd", "auth.bootstrap_token_created", "", path)
	return path, true, nil
}

// Serve runs listeners and background loops until ctx is cancelled.
func (a *App) Serve(ctx context.Context) error {
	if ok, why := a.Tmux.Available(); !ok {
		a.Log.Warn("tmux unavailable; tasks cannot start", "reason", why)
	}
	// Rows stored before usage carried a model are split where the transcript allows. This runs
	// before sessions are re-attached and before the hook listener opens, so no live reading can
	// be written between its check and its write.
	if n, err := a.Usage.BackfillModels(ctx, a.Providers.Get); err != nil {
		a.Log.Warn("splitting old usage rows by model failed", "split", n, "err", err)
	} else if n > 0 {
		a.Log.Info("old usage rows split by model", "rows", n)
	}
	rep := a.Tasks.Recover(ctx)
	a.Audit.Record(ctx, "hostd", "daemon.start", a.Cfg.Addr(), fmt.Sprintf("reattached=%d finished=%d unrecoverable=%d", len(rep.Reattached), len(rep.Finished), len(rep.Unrecoverable)))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	run := func(f func(context.Context)) { wg.Add(1); go func() { defer wg.Done(); f(ctx) }() }
	run(a.Monitor.Run)
	run(a.Tasks.Run)
	if a.Cfg.Power.KeepAwake && power.Supported() {
		run(func(ctx context.Context) { a.Power.Run(ctx, a.Tasks.RunningTaskCount, 10*time.Second) })
	}
	if a.Alerts != nil {
		run(a.Alerts.Run)
		switch {
		case a.WebPush != nil && a.Cfg.Notifications.WebhookURL != "":
			a.Log.Info("alerts: web push enabled; notifications.webhook_url is used when push reaches no device")
		case a.WebPush != nil:
			a.Log.Info("alerts: web push enabled")
		default:
			a.Log.Info("push webhook enabled: attention events are sent to notifications.webhook_url")
		}
	}
	// Plan limits: what the agents keep on disk every minute (before any task runs), and the
	// account's current limits asked from the agents' CLIs every plan_limit_refresh_minutes, so a window
	// that reset with no session since still shows. A failure is logged once until it changes
	// or clears.
	every := func(d time.Duration, what string, f func(context.Context, []agent.Provider) error) {
		run(func(ctx context.Context) {
			t := time.NewTicker(d)
			defer t.Stop()
			last := ""
			for {
				err := f(ctx, a.Providers.All())
				if msg := fmt.Sprint(err); err != nil && msg != last {
					a.Log.Warn(what+" failed", "err", err)
					last = msg
				} else if err == nil {
					last = ""
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	every(time.Minute, "reading the agents' plan limits", a.Usage.RecordLocalLimits)
	if a.Cfg.Agents.UsageFromAllSessions {
		every(time.Minute, "reading the agents' session files", func(ctx context.Context, ps []agent.Provider) error {
			return a.Usage.ScanSessions(ctx, ps, time.Local)
		})
	}
	if m := a.Cfg.Agents.PlanLimitRefreshMinutes; m > 0 {
		every(time.Duration(m)*time.Minute, "asking the agents for their plan limits", a.Usage.RecordFetchedLimits)
	}
	run(func(ctx context.Context) {
		t := time.NewTicker(6 * time.Hour)
		defer t.Stop()
		for {
			// Events and read Inbox entries share the retention window.
			retention := time.Duration(max(a.Cfg.Events.RetentionDays, 1)) * 24 * time.Hour
			if err := a.Bus.Prune(ctx, retention); err != nil {
				a.Log.Warn("pruning old events failed", "err", err)
			}
			if err := a.Inbox.Prune(ctx, retention); err != nil {
				a.Log.Warn("pruning old notifications failed", "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})

	main := &http.Server{Addr: a.Cfg.Addr(), Handler: a.Handler, ReadHeaderTimeout: 10 * time.Second}
	errs := make(chan error, 2)
	ln, err := net.Listen("tcp", a.Cfg.Addr())
	if err != nil {
		return describeListenError(a.Cfg.Addr(), err)
	}
	// The bound port is the single-instance lock: only now may leftover verify commands be
	// killed, or a second hostd would kill the running one's.
	a.Tasks.RecoverVerifies(ctx)
	go func() {
		if a.Cfg.TLSEnabled() {
			main.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			errs <- main.ServeTLS(ln, a.Cfg.Server.TLS.CertFile, a.Cfg.Server.TLS.KeyFile)
		} else {
			errs <- main.Serve(ln)
		}
	}()
	scheme := map[bool]string{true: "https", false: "http"}[a.Cfg.TLSEnabled()]
	a.Log.Info("hostd listening", "url", scheme+"://"+a.Cfg.Addr(), "tls", a.Cfg.TLSEnabled(), "loopback_only", a.Cfg.IsLoopbackBind())

	var hooks *http.Server
	if !a.hooksOnMain() {
		hooks = &http.Server{Addr: a.HookAddr(), Handler: a.Handler, ReadHeaderTimeout: 10 * time.Second}
		hl, err := net.Listen("tcp", a.HookAddr())
		if err != nil {
			main.Close()
			return describeListenError(a.HookAddr(), err)
		}
		go func() { errs <- hooks.Serve(hl) }()
		a.Log.Info("agent hook listener", "addr", a.HookAddr())
	}

	select {
	case <-ctx.Done():
	case err := <-errs:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
			wg.Wait()
			return err
		}
	}
	shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	main.Shutdown(shutdown)
	if hooks != nil {
		hooks.Shutdown(shutdown)
	}
	cancel()
	wg.Wait()
	a.Log.Info("hostd stopped; managed agent sessions keep running in tmux")
	return nil
}

func describeListenError(addr string, err error) error {
	return fmt.Errorf("cannot listen on %s: %w (is another hostd running, or is the address not assigned to this machine?)", addr, err)
}

// Close releases the database.
func (a *App) Close() {
	if sqlDB, err := a.DB.DB(); err == nil {
		sqlDB.Close()
	}
}

// repoVerify maps repository names to their verify command (POST /tasks/{id}/verify).
func repoVerify(cfg config.Config) map[string]task.VerifySettings {
	out := map[string]task.VerifySettings{}
	for name, r := range cfg.Workspace.Repositories {
		if r.Verify != nil {
			out[name] = task.VerifySettings{Command: r.Verify.Command, Timeout: config.Seconds(r.Verify.TimeoutSeconds)}
		}
	}
	return out
}

// repoSettings maps repository names to isolation, start point, checks and guarded paths. Names
// that are not registered yet are logged (likely a typo) but kept, so registering the
// repository later picks the settings up without a restart.
func repoSettings(cfg config.Config, ws *workspace.Manager, log *slog.Logger) (isolation, baseRef map[string]string, checks map[string][]check.Rule, guards map[string][]string) {
	guards = make(map[string][]string)
	checks = make(map[string][]check.Rule)
	isolation, baseRef = map[string]string{}, map[string]string{}
	for name, r := range cfg.Workspace.Repositories {
		if len(r.GuardedPaths) > 0 {
			guards[name] = r.GuardedPaths
		}
		if len(r.Checks) > 0 {
			checks[name] = r.Checks
		}
		if r.Isolation != "" {
			isolation[name] = r.Isolation
		}
		if r.BaseRef != "" {
			baseRef[name] = r.BaseRef
		}
		if _, err := ws.FindRepository(context.Background(), name); err != nil {
			log.Warn("workspace.repositories: no registered repository has this name; the setting applies once one does", "name", name)
		}
	}
	return isolation, baseRef, checks, guards
}
