// Package api exposes the versioned REST API, the event WebSocket and the
// embedded mobile web client. Handlers only translate HTTP to module calls;
// business rules live in the domain packages.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/session"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// Deps are the modules the API serves.
type Deps struct {
	Config    config.Config
	Log       *slog.Logger
	Tokens    Tokens
	Audit     Audit
	Bus       Events
	Inbox     Inbox
	Approvals Approvals
	Tasks     Tasks
	Providers Providers
	Workspace Repositories
	Monitor   Monitor
	Usage     Usage
	Commands  Commands
	Tmux      Terminals
	Host      HostInfo // nil: no SSH host key fingerprints
	WebFS     fs.FS    // embedded mobile web client; nil disables it
	Version   string
	StartedAt time.Time
	// AckStore remembers each client's last acknowledged event cursor.
	AckStore func(clientID string, seq int64)
	// Power keeps the computer awake while tasks are active; nil in tests.
	Power Power
	// Push sends Web Push alerts; nil while notifications.web_push is disabled.
	Push Push
	// PushSubs stores push subscriptions; set even while push is disabled, so a phone
	// can still turn alerts off.
	PushSubs PushSubscriptions
}

type Server struct {
	d     Deps
	hosts map[string]bool // allowed Host header names, from config.AllowedHosts
	// build names this hostd and its embedded web app for the streams' hello: Version plus a
	// hash of the web files. Version alone stays the same across rebuilds, but a running
	// page must reload whenever the app.js it runs is not the one hostd serves.
	build string
}

const (
	ctxClient  = "client"
	ctxTokenID = "token_id" // full id of the caller's client token
)

// NewRouter builds the HTTP handler.
func NewRouter(d Deps) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	s := &Server{d: d, hosts: map[string]bool{}, build: d.Version}
	for _, h := range d.Config.AllowedHosts() {
		s.hosts[h] = true
	}
	r := gin.New()
	// hostAllowed comes before every route, the static files included.
	r.Use(gin.Recovery(), s.securityHeaders, s.hostAllowed, s.cors, s.accessLog, s.compress)
	r.MaxMultipartMemory = 1 << 20

	r.GET("/health", s.health)
	// Provider hooks: loopback only, authenticated by the per-task hook token.
	r.POST("/api/v1/hooks/:provider/:event", s.loopbackOnly, s.hook)
	// The WebSocket authenticates in its first message (browsers cannot set headers).
	r.GET("/api/v1/events/stream", s.stream)
	r.GET("/api/v1/sessions/:id/stream", s.sessionStream)

	v1 := r.Group("/api/v1", s.auth)
	v1.GET("/auth/check", s.authCheck)
	v1.GET("/host/status", s.hostStatus)
	v1.GET("/host/resources", s.hostResources)
	v1.PUT("/host/thresholds", s.setThresholds)
	v1.GET("/host/ssh", s.hostSSH)

	v1.GET("/providers", s.providers)
	v1.GET("/providers/:id/capabilities", s.providerCaps)

	v1.GET("/repositories", s.listRepos)
	v1.POST("/repositories", s.addRepo)

	v1.GET("/tasks", s.listTasks)
	v1.POST("/tasks", s.createTask)
	v1.GET("/tasks/:id", s.getTask)
	v1.GET("/tasks/:id/diff", s.taskDiff)
	v1.GET("/tasks/:id/checks", s.taskChecks)
	v1.POST("/tasks/:id/verify", s.verifyTask)
	v1.POST("/tasks/:id/start", s.startTask)
	v1.POST("/tasks/:id/cancel", s.cancelTask)
	v1.POST("/tasks/:id/complete", s.completeTask)
	v1.POST("/tasks/:id/resume", s.resumeTask)
	v1.POST("/tasks/:id/archive", s.archiveTask)
	v1.GET("/tasks/:id/worktree", s.taskWorktree)
	v1.POST("/tasks/:id/worktree/remove", s.removeTaskWorktree)
	v1.POST("/tasks/:id/reply", s.replyTask)

	v1.GET("/sessions", s.listSessions)
	v1.GET("/sessions/:id", s.getSession)
	v1.GET("/sessions/:id/output", s.sessionOutput)
	v1.POST("/sessions/:id/input", s.sessionInput)
	v1.POST("/sessions/:id/resize", s.sessionResize)

	v1.GET("/events", s.listEvents)
	v1.GET("/notifications", s.listNotifications)
	v1.GET("/inbox", s.inbox)
	v1.POST("/notifications/:id/read", s.readNotification)
	v1.POST("/notifications/read-all", s.readAll)

	v1.GET("/approvals", s.listApprovals)
	v1.POST("/approvals/:id/approve", s.approve)
	v1.POST("/approvals/:id/reject", s.reject)
	v1.POST("/approvals/:id/answer", s.answer)

	v1.GET("/commands", s.listCommands)
	v1.POST("/commands/parse", s.parseCommand)
	v1.POST("/commands/execute", s.executeCommand)
	v1.GET("/commands/history", s.commandHistory)

	// Endpoints are capability URLs, so they travel in JSON bodies, never in the path.
	v1.GET("/push", s.pushInfo)
	v1.POST("/push/status", s.pushStatus)
	v1.POST("/push/subscriptions", s.pushSubscribe)
	v1.POST("/push/subscriptions/delete", s.pushUnsubscribe)
	v1.POST("/push/test", s.pushTest)

	v1.GET("/usage", s.usageSummary)
	v1.GET("/usage/agents", s.usageAgents)
	v1.GET("/audit", s.auditLog)

	if d.WebFS != nil {
		static := http.FileServer(http.FS(d.WebFS))
		etags := webETags(d.WebFS)
		s.build = d.Version + "+" + webHash(etags)
		r.NoRoute(func(c *gin.Context) {
			if strings.HasPrefix(c.Request.URL.Path, "/api/") {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
			// Embedded files carry no modification time, so an iOS Home Screen app kept running
			// the previous app.js after hostd was rebuilt. Browsers revalidate every load
			// (no-cache) against a content hash: unchanged files answer 304 with no body.
			c.Header("Cache-Control", "no-cache")
			if tag, ok := etags[c.Request.URL.Path]; ok {
				c.Header("ETag", tag)
			}
			static.ServeHTTP(c.Writer, c.Request)
		})
	}
	return r
}

// webETags maps each embedded file's URL path to a weak content-hash ETag ("/" is
// index.html). Weak, because the same tag covers the gzip and the identity body.
func webETags(fsys fs.FS) map[string]string {
	tags := map[string]string{}
	fs.WalkDir(fsys, ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		tag := `W/"` + hex.EncodeToString(sum[:8]) + `"`
		tags["/"+name] = tag
		if name == "index.html" {
			tags["/"] = tag
		}
		return nil
	})
	return tags
}

// webHash is a short hash over every web file's ETag, so it changes with any of them.
func webHash(etags map[string]string) string {
	paths := make([]string, 0, len(etags))
	for p := range etags {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		h.Write([]byte(p + " " + etags[p] + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

// hostAllowed refuses a Host header that names no address of this daemon (421). A page on
// another site that rebinds its DNS name to 127.0.0.1 still sends its own name, so it
// cannot use the browser to reach the API, the WebSocket or the hooks. The port is ignored.
func (s *Server) hostAllowed(c *gin.Context) {
	if s.hosts[hostName(c.Request.Host)] {
		c.Next()
		return
	}
	if s.d.Log != nil {
		h := c.Request.Host
		if len(h) > 100 {
			h = h[:100] + "…"
		}
		s.d.Log.Debug("refused request for an unknown host", "host", security.Redact(h), "path", c.Request.URL.Path)
	}
	c.AbortWithStatusJSON(http.StatusMisdirectedRequest, gin.H{"error": "unknown host: open the app at its configured address", "code": "host_not_allowed"})
}

// hostName returns the lower-case host of a Host header, without port or brackets.
func hostName(hostport string) string {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(h, "[]")), ".")
}

func (s *Server) securityHeaders(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' https: wss: http: ws:; style-src 'self'; script-src 'self'; img-src 'self' data:")
	if s.d.Config.TLSEnabled() {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	c.Next()
}

// cors only admits explicitly configured extra origins.
func (s *Server) cors(c *gin.Context) {
	origin := c.GetHeader("Origin")
	if origin != "" && s.originAllowed(origin, c.Request.Host) {
		h := c.Writer.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Vary", "Origin")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, OPTIONS")
	}
	if c.Request.Method == http.MethodOptions {
		c.AbortWithStatus(http.StatusNoContent)
		return
	}
	c.Next()
}

func (s *Server) originAllowed(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Host == host {
		return true
	}
	for _, o := range s.d.Config.Server.AllowedOrigins {
		if strings.EqualFold(strings.TrimRight(o, "/"), origin) {
			return true
		}
	}
	return false
}

func (s *Server) accessLog(c *gin.Context) {
	start := time.Now()
	c.Next()
	if c.Request.URL.Path == "/health" || strings.HasPrefix(c.Request.URL.Path, "/api/v1/sessions/") && c.Request.Method == http.MethodGet {
		return
	}
	if strings.HasPrefix(c.Request.URL.Path, "/api/") {
		s.d.Log.Debug("http", "method", c.Request.Method, "path", c.Request.URL.Path, "status", c.Writer.Status(),
			"remote", remoteIP(c.Request), "ms", time.Since(start).Milliseconds())
	}
}

// auth requires a valid client token (Authorization: Bearer pat_...).
func (s *Server) auth(c *gin.Context) {
	h := c.GetHeader("Authorization")
	token := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	if h == "" || token == h {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required", "code": "auth_required"})
		return
	}
	client, err := s.d.Tokens.Verify(c.Request.Context(), token, remoteIP(c.Request))
	if err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, security.ErrLockedOut) {
			code = http.StatusTooManyRequests
		}
		s.auditAuthFailure(c.Request, err)
		c.AbortWithStatusJSON(code, gin.H{"error": err.Error(), "code": "auth_failed"})
		return
	}
	c.Set(ctxClient, client.Name+"#"+client.ID[:8])
	c.Set(ctxTokenID, client.ID)
	c.Next()
}

// auditAuthFailure records a refused token when the token store marks it worth a row.
func (s *Server) auditAuthFailure(r *http.Request, err error) {
	var ae *security.AuthError
	if errors.As(err, &ae) && ae.Action != "" {
		s.d.Audit.Record(r.Context(), remoteIP(r), ae.Action, r.URL.Path, ae.Detail)
	}
}

// proxyHeaders mark a request relayed by a local reverse proxy such as `tailscale serve`:
// its TCP peer is loopback, but the client is another device.
var proxyHeaders = []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded", "Tailscale-User-Login"}

func (s *Server) loopbackOnly(c *gin.Context) {
	ip := net.ParseIP(remoteIP(c.Request))
	proxied := false
	for _, h := range proxyHeaders {
		proxied = proxied || c.GetHeader(h) != ""
	}
	if ip == nil || !ip.IsLoopback() || proxied {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "hooks are only accepted from this host"})
		return
	}
	c.Next()
}

// remoteIP uses the TCP peer address only (no proxy headers are trusted).
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func actor(c *gin.Context) string {
	if v, ok := c.Get(ctxClient); ok {
		return v.(string)
	}
	return "anonymous"
}

// writeCtx is the ctx for a handler's writes: it keeps the request's values but not its
// cancellation, so a client that disconnects mid-request cannot roll back half of them.
func writeCtx(c *gin.Context) context.Context { return context.WithoutCancel(c.Request.Context()) }

// fail maps domain errors to HTTP status codes.
func fail(c *gin.Context, err error) {
	code := http.StatusBadRequest
	switch {
	case errors.Is(err, task.ErrNotFound), errors.Is(err, approval.ErrNotFound), errors.Is(err, workspace.ErrNotInChanges):
		code = http.StatusNotFound
	case errors.Is(err, task.ErrInvalidState), errors.Is(err, approval.ErrDuplicate), errors.Is(err, approval.ErrMismatch), errors.Is(err, approval.ErrNotWaiting), errors.Is(err, approval.ErrNotReviewable),
		errors.Is(err, approval.ErrAnswerRequired),
		errors.Is(err, session.ErrClientAttached):
		code = http.StatusConflict
	case errors.Is(err, approval.ErrExpired), errors.Is(err, task.ErrWorkdirGone):
		code = http.StatusGone
	case errors.Is(err, command.ErrUnknownCommand):
		code = http.StatusNotFound
	case errors.Is(err, command.ErrInvalidParams):
		code = http.StatusUnprocessableEntity
	case errors.Is(err, command.ErrConfirmation):
		code = http.StatusPreconditionFailed
	case errors.Is(err, task.ErrHookUnauthorized):
		code = http.StatusUnauthorized
	case errors.Is(err, agent.ErrUnsupported):
		code = http.StatusNotImplemented
	case errors.Is(err, approval.ErrUnavailable), errors.Is(err, task.ErrUnavailable):
		code = http.StatusServiceUnavailable
	case errors.Is(err, task.ErrVerifyNotStarted):
		code = http.StatusInternalServerError
	}
	c.AbortWithStatusJSON(code, gin.H{"error": security.Redact(err.Error())})
}
