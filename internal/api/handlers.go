package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/power"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

func (s *Server) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok", "version": s.d.Version, "time": time.Now().UTC()})
}

func (s *Server) authCheck(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"authenticated": true, "client": actor(c)})
}

func (s *Server) hostStatus(c *gin.Context) {
	snap := s.d.Monitor.Last()
	tmuxOK, tmuxVer := s.d.Tmux.Available()
	c.JSON(http.StatusOK, gin.H{
		"available": true, "hostname": snap.Hostname, "version": s.d.Version,
		"started_at": s.d.StartedAt, "uptime_seconds": int(time.Since(s.d.StartedAt).Seconds()),
		"last_heartbeat": snap.SampledAt, "server_time": time.Now().UTC(),
		"tls": s.d.Config.TLSEnabled(), "bind_address": s.d.Config.Server.BindAddress, "loopback_only": s.d.Config.IsLoopbackBind(),
		"tmux":  gin.H{"available": tmuxOK, "version": tmuxVer, "socket": s.d.Tmux.SocketName()},
		"tasks": s.d.Tasks.Counts(c.Request.Context()), "running_tasks": snap.RunningTasks, "active_sessions": snap.ActiveSessions,
		"max_concurrent_tasks": s.d.Tasks.MaxConcurrent(), "unread_notifications": s.d.Inbox.UnreadCount(c.Request.Context()),
		"pending_approvals": countPending(c.Request.Context(), s.d.Approvals), "latest_event_seq": s.d.Bus.LatestSeq(c.Request.Context()),
		"connected_clients": s.d.Bus.SubscriberCount(),
		"keep_awake": gin.H{"enabled": s.d.Config.Power.KeepAwake && power.Supported(),
			"active": s.d.Power != nil && s.d.Power.Active()},
	})
}

func countPending(ctx context.Context, a Approvals) int {
	l, _ := a.List(ctx, "pending", "", 500)
	return len(l)
}

func (s *Server) hostResources(c *gin.Context) {
	hours, _ := strconv.Atoi(c.DefaultQuery("hours", "1"))
	if hours <= 0 || hours > 72 {
		hours = 1
	}
	hist, err := s.d.Monitor.History(c.Request.Context(), time.Now().UTC().Add(-time.Duration(hours)*time.Hour), 0)
	if err != nil {
		fail(c, err)
		return
	}
	totals, _ := s.d.Usage.Summary(c.Request.Context(), time.Time{})
	c.JSON(http.StatusOK, gin.H{"current": s.d.Monitor.Last(), "history": mapAll(hist, toHostMetricDTO), "usage": totals})
}

func (s *Server) setThresholds(c *gin.Context) {
	var th resource.Thresholds
	if err := c.ShouldBindJSON(&th); err != nil {
		fail(c, err)
		return
	}
	if err := s.d.Monitor.SetThresholds(th); err != nil {
		fail(c, err)
		return
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "host.thresholds", "", strconv.FormatFloat(th.CPU, 'f', 0, 64)+"/"+strconv.FormatFloat(th.Memory, 'f', 0, 64)+"/"+strconv.FormatFloat(th.Disk, 'f', 0, 64))
	c.JSON(http.StatusOK, th)
}

// hostSSH reports what a client needs to open a verified SSH terminal: the
// username, port and this host's SSH host key fingerprints for out-of-band checks.
func (s *Server) hostSSH(c *gin.Context) {
	u, _ := user.Current()
	name := ""
	if u != nil {
		name = u.Username
	}
	var fps []string
	if s.d.Host != nil {
		fps = s.d.Host.SSHHostKeyFingerprints()
	}
	c.JSON(http.StatusOK, gin.H{
		"username": name, "port": s.d.Config.Terminal.SSHPort, "host_key_fingerprints": fps,
		"tmux_socket": s.d.Tmux.SocketName(),
		"note":        "An SSH terminal runs with the full permissions of this operating-system account. Verify the fingerprint on first connection.",
	})
}

func (s *Server) providers(c *gin.Context) { c.JSON(http.StatusOK, s.d.Providers.List()) }

func (s *Server) providerCaps(c *gin.Context) {
	p, err := s.d.Providers.Get(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	ok, ver := s.d.Providers.Detect(p)
	c.JSON(http.StatusOK, gin.H{"capabilities": p.Capabilities(), "available": ok, "version": ver})
}

func (s *Server) listRepos(c *gin.Context) {
	repos, err := s.d.Workspace.ListRepositories(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	// Each repository carries the isolation a task gets when it does not choose, and where
	// its new worktree starts when the task names no start point ("": the main checkout's
	// HEAD), so the new-task form can show them.
	type repoView struct {
		repositoryDTO
		Isolation string `json:"isolation"`
		BaseRef   string `json:"base_ref"`
	}
	out := make([]repoView, len(repos))
	for i, r := range repos {
		out[i] = repoView{toRepositoryDTO(r), s.d.Tasks.DefaultIsolation(r.Name), s.d.Tasks.DefaultBaseRef(r.Name)}
	}
	c.JSON(http.StatusOK, gin.H{"repositories": out, "allowed_roots": s.d.Workspace.Guard().Roots(),
		"default_isolation": s.d.Tasks.DefaultIsolation(""), "default_base_ref": s.d.Tasks.DefaultBaseRef("")})
}

func (s *Server) addRepo(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	repo, err := s.d.Workspace.AddRepository(c.Request.Context(), req.Name, req.Path)
	if err != nil {
		fail(c, err)
		return
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "repository.add", repo.ID, repo.Path)
	c.JSON(http.StatusCreated, toRepositoryDTO(repo))
}

func (s *Server) listTasks(c *gin.Context) {
	ts, err := s.d.Tasks.List(c.Request.Context(), task.ListFilter{Status: c.Query("status"), IncludeArchived: c.Query("archived") == "1", ActiveOnly: c.Query("active") == "1"})
	if err != nil {
		fail(c, err)
		return
	}
	repos := s.repositories(c.Request.Context())
	out := make([]TaskDTO, len(ts))
	for i, t := range ts {
		out[i] = toTaskDTONamed(t, repos)
	}
	resp := gin.H{"tasks": out}
	// The agent's last reply per task lets the Work cards show it without another request.
	// A failure here must not fail the list: the cards then show no reply.
	if s.d.Inbox != nil {
		ids := make([]string, len(ts))
		for i, t := range ts {
			ids[i] = t.ID
		}
		if replies, err := s.d.Inbox.LastReplies(c.Request.Context(), ids, lastReplyMaxRunes); err != nil {
			if s.d.Log != nil {
				s.d.Log.Warn("last replies for the task list", "err", err)
			}
		} else {
			resp["last_replies"] = replies
		}
	}
	c.JSON(http.StatusOK, resp)
}

// lastReplyMaxRunes caps the reply text sent with the task list (the card shows 2 lines).
const lastReplyMaxRunes = 280

func (s *Server) createTask(c *gin.Context) {
	var req task.CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	t, err := s.d.Tasks.Create(writeCtx(c), req, actor(c))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, toTaskDTO(t))
}

func (s *Server) getTask(c *gin.Context) {
	t, err := s.d.Tasks.Get(c.Request.Context(), c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	notes, _ := s.d.Inbox.List(c.Request.Context(), notification.Filter{TaskID: t.ID, Limit: 50})
	approvals, _ := s.d.Approvals.List(c.Request.Context(), "", t.ID, 50)
	use, _ := s.d.Usage.ForTask(c.Request.Context(), t.ID)
	events, _ := s.d.Bus.List(c.Request.Context(), event.Query{TaskID: t.ID, Limit: 200, Latest: true})
	// The sheet shows these buttons and offers a reply box only when can_reply.
	resp := gin.H{"task": toTaskDTONamed(t, s.repositories(c.Request.Context())),
		"actions": task.Actions(t, worktreeLive(t), s.d.Tasks.VerifyAction(c.Request.Context(), t)), "can_reply": canReply(t, s.d.Config.Terminal.WebInputEnabled), "notifications": mapAll(notes, toNotificationDTO), "approvals": mapAll(approvals, toApprovalDTO),
		"usage": mapAll(use, toAgentUsageDTO), "events": mapAll(events, toEventDTO)}
	if t.SessionID != "" {
		if live, err := s.d.Tasks.LiveSession(c.Request.Context(), t.SessionID); err == nil {
			resp["session"] = toSessionStatusDTO(live)
		}
	}
	c.JSON(http.StatusOK, resp)
}

// taskDiff lists what a task changed; with ?path= it returns that file's patch.
func (s *Server) taskDiff(c *gin.Context) {
	if path := c.Query("path"); path != "" {
		d, err := s.d.Tasks.DiffFile(writeCtx(c), c.Param("id"), path, actor(c)) // audited: a write
		if err != nil {
			fail(c, err)
			return
		}
		c.JSON(http.StatusOK, d)
		return
	}
	d, err := s.d.Tasks.Diff(c.Request.Context(), c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, d)
}

// taskChecks returns the latest recorded test, build and lint results of a task.
func (s *Server) taskChecks(c *gin.Context) {
	l, err := s.d.Tasks.Checks(c.Request.Context(), c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, toCheckListDTO(l))
}

// verifyTask starts the task's repository's verify command, which hostd runs itself in the
// task's work tree. The command comes from the configuration only: a body that names one, or
// anything else, is refused.
func (s *Server) verifyTask(c *gin.Context) {
	var body map[string]json.RawMessage
	if !optionalJSON(c, &body) {
		return
	}
	if _, ok := body["command"]; ok {
		fail(c, errors.New("verify runs the command set in the repository's configuration; a request cannot choose it"))
		return
	}
	if len(body) > 0 {
		fail(c, errors.New("verify takes no parameters"))
		return
	}
	run, err := s.d.Tasks.Verify(writeCtx(c), c.Param("id"), actor(c))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, toVerifyRunDTO(run))
}

func (s *Server) taskAction(c *gin.Context, fn func(ctx context.Context, id, actor string) (domain.Task, error)) {
	t, err := fn(writeCtx(c), c.Param("id"), actor(c))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, toTaskDTO(t))
}

func (s *Server) startTask(c *gin.Context) {
	s.taskAction(c, s.d.Tasks.Start)
}
func (s *Server) cancelTask(c *gin.Context) {
	s.taskAction(c, s.d.Tasks.Cancel)
}
func (s *Server) completeTask(c *gin.Context) {
	s.taskAction(c, s.d.Tasks.Complete)
}
func (s *Server) resumeTask(c *gin.Context) {
	s.taskAction(c, s.d.Tasks.Resume)
}

// archiveTask accepts an optional body {remove_worktree, loss_hash}; without one, a
// worktree whose removal would delete something is kept.
func (s *Server) archiveTask(c *gin.Context) {
	var opt task.ArchiveOptions
	if !optionalJSON(c, &opt) {
		return
	}
	res, err := s.d.Tasks.Archive(writeCtx(c), c.Param("id"), actor(c), opt)
	if err != nil {
		worktreeFail(c, err)
		return
	}
	c.JSON(http.StatusOK, toTaskResultDTO(res))
}

func (s *Server) taskWorktree(c *gin.Context) {
	p, err := s.d.Tasks.WorktreePreview(c.Request.Context(), c.Param("id"))
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, p)
}

func (s *Server) removeTaskWorktree(c *gin.Context) {
	var req struct {
		LossHash string `json:"loss_hash"`
	}
	if !optionalJSON(c, &req) {
		return
	}
	res, err := s.d.Tasks.RemoveWorktree(writeCtx(c), c.Param("id"), actor(c), req.LossHash)
	if err != nil {
		worktreeFail(c, err)
		return
	}
	c.JSON(http.StatusOK, toTaskResultDTO(res))
}

// worktreeFail answers a refused removal with 409 and the current preview, so the client
// can show the user what changed.
func worktreeFail(c *gin.Context, err error) {
	var pe *task.PreviewError
	if errors.As(err, &pe) {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "preview": pe.Preview})
		return
	}
	fail(c, err)
}

// optionalJSON decodes a JSON body into v when there is one (an empty body keeps v's zero
// value); it answers 400 and reports false for a malformed body.
func optionalJSON(c *gin.Context, v any) bool {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 64<<10))
	if err != nil {
		fail(c, err)
		return false
	}
	if strings.TrimSpace(string(body)) == "" {
		return true
	}
	if err := json.Unmarshal(body, v); err != nil {
		fail(c, errors.New("invalid JSON body: "+err.Error()))
		return false
	}
	return true
}

func (s *Server) listSessions(c *gin.Context) {
	ss, err := s.d.Tasks.Sessions(c.Request.Context(), c.Query("active") == "1")
	if err != nil {
		fail(c, err)
		return
	}
	if c.Query("with_task") != "1" {
		c.JSON(http.StatusOK, gin.H{"sessions": mapAll(ss, toAgentSessionDTO)})
		return
	}
	// The Terminal tab names each session by its task, so it needs no task list.
	var ids []string
	seen := map[string]bool{}
	for _, x := range ss {
		if !seen[x.TaskID] {
			seen[x.TaskID] = true
			ids = append(ids, x.TaskID)
		}
	}
	tasks, err := s.d.Tasks.ByIDs(c.Request.Context(), ids)
	if err != nil {
		fail(c, err)
		return
	}
	repos := s.repositories(c.Request.Context())
	out := make([]sessionWithTaskDTO, len(ss))
	for i, x := range ss {
		out[i] = sessionWithTaskDTO{agentSessionDTO: toAgentSessionDTO(x)}
		if t, ok := tasks[x.TaskID]; ok {
			out[i].Task = &sessionTaskRef{Title: t.Title, Status: t.Status, Archived: t.Archived, RepoName: domain.RepoName(t, repos)}
		}
	}
	c.JSON(http.StatusOK, gin.H{"sessions": out})
}

// canReply: a quick reply can be sent to t from a phone (POST /tasks/{id}/reply accepts it).
func canReply(t domain.Task, webInput bool) bool {
	return t.Mode == agent.ModeInteractive && t.Status == domain.StatusWaitingForInput && webInput
}

// repositories lists the registered repositories for naming tasks. A failure only costs
// the names (they fall back to folder names), so it is logged, not returned.
func (s *Server) repositories(ctx context.Context) []domain.Repository {
	if s.d.Workspace == nil {
		return nil
	}
	repos, err := s.d.Workspace.ListRepositories(ctx)
	if err != nil && s.d.Log != nil {
		s.d.Log.Warn("repositories for task names", "err", err)
	}
	return repos
}

func (s *Server) getSession(c *gin.Context) {
	live, err := s.d.Tasks.LiveSession(c.Request.Context(), c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, toSessionStatusDTO(live))
}

func (s *Server) sessionOutput(c *gin.Context) {
	lines, _ := strconv.Atoi(c.DefaultQuery("lines", "500"))
	if lines < 0 || lines > 10000 {
		lines = 500
	}
	out, live, err := s.d.Tasks.Output(c.Request.Context(), c.Param("id"), lines, c.Query("ansi") == "1")
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"output": out, "live": live, "captured_at": time.Now().UTC()})
}

// webInputAllowed answers 403 and returns false when clients may not type into sessions.
func (s *Server) webInputAllowed(c *gin.Context) bool {
	if !s.d.Config.Terminal.WebInputEnabled {
		c.JSON(http.StatusForbidden, gin.H{"error": "terminal input from clients is disabled (terminal.web_input_enabled); use SSH"})
		return false
	}
	return true
}

func (s *Server) sessionInput(c *gin.Context) {
	if !s.webInputAllowed(c) {
		return
	}
	var req struct {
		Text string   `json:"text"`
		Keys []string `json:"keys"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	if err := s.d.Tasks.SendInput(writeCtx(c), c.Param("id"), req.Text, req.Keys, actor(c)); err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sent": true})
}

// replyTask types a one-line answer into a task that is waiting for input (Inbox quick reply).
func (s *Server) replyTask(c *gin.Context) {
	if !s.webInputAllowed(c) {
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	t, err := s.d.Tasks.Reply(writeCtx(c), c.Param("id"), req.Text, actor(c))
	if errors.Is(err, task.ErrNotWaiting) {
		c.AbortWithStatusJSON(http.StatusConflict, gin.H{"error": err.Error(), "status": t.Status})
		return
	}
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sent": true})
}

func (s *Server) sessionResize(c *gin.Context) {
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	if err := s.d.Tasks.Resize(c.Request.Context(), c.Param("id"), req.Cols, req.Rows); err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"cols": req.Cols, "rows": req.Rows})
}

func (s *Server) listEvents(c *gin.Context) {
	since, _ := strconv.ParseInt(c.DefaultQuery("since", "0"), 10, 64)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "200"))
	var types []string
	if t := c.Query("type"); t != "" {
		types = strings.Split(t, ",")
	}
	evs, err := s.d.Bus.List(c.Request.Context(), event.Query{SinceSeq: since, TaskID: c.Query("task_id"), SessionID: c.Query("session_id"), Types: types, Limit: limit})
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"events": mapAll(evs, toEventDTO), "latest_seq": s.d.Bus.LatestSeq(c.Request.Context())})
}

func (s *Server) listNotifications(c *gin.Context) {
	since, _ := strconv.ParseInt(c.DefaultQuery("since", "0"), 10, 64)
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	ns, err := s.d.Inbox.List(c.Request.Context(), notification.Filter{UnreadOnly: c.Query("unread") == "1", Type: c.Query("type"),
		Severity: c.Query("severity"), TaskID: c.Query("task_id"), SinceSeq: since, Limit: limit})
	if err != nil {
		fail(c, err)
		return
	}
	items, err := s.inboxState(c.Request.Context(), ns)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"notifications": items, "unread": s.d.Inbox.UnreadCount(c.Request.Context())})
}

// inboxState loads the current state of the listed items' approvals and tasks (one batch
// query each) and attaches it.
func (s *Server) inboxState(ctx context.Context, ns []domain.Notification) ([]inboxItem, error) {
	approvals, tasks, latest, err := s.inboxLoad(ctx, ns)
	if err != nil {
		return nil, err
	}
	return inboxItems(ns, approvals, tasks, latest, s.repositories(ctx)), nil
}

// inbox serves the Inbox ready to show: filtered, folded per task, each card with its
// buttons (notification.ViewItems). latest_seq is read before the list, so an event the
// client sees with a higher seq is not in it yet: Inbox rows commit with their event.
func (s *Server) inbox(c *gin.Context) {
	ctx := c.Request.Context()
	filter := c.DefaultQuery("filter", notification.FilterAll)
	switch filter {
	case notification.FilterAll, notification.FilterUnread, notification.FilterApprovals, notification.FilterProblems:
	default:
		fail(c, errors.New("filter must be all, unread, approvals or problems"))
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "200"))
	seq := s.d.Bus.LatestSeq(ctx)
	ns, err := s.d.Inbox.List(ctx, notification.Filter{UnreadOnly: filter == notification.FilterUnread, Limit: limit})
	if err != nil {
		fail(c, err)
		return
	}
	approvals, tasks, latest, err := s.inboxLoad(ctx, ns)
	if err != nil {
		fail(c, err)
		return
	}
	states := notification.ItemStates(ns, approvals, tasks, latest)
	items := notification.ViewItems(ns, states, tasks, s.repositories(ctx), filter, s.d.Config.Terminal.WebInputEnabled)
	c.JSON(http.StatusOK, gin.H{"items": mapAll(items, toInboxCardDTO), "unread": s.d.Inbox.UnreadCount(ctx), "latest_seq": seq})
}

// inboxLoad batch-loads the listed items' approvals, tasks and newest prompt seqs.
func (s *Server) inboxLoad(ctx context.Context, ns []domain.Notification) (map[string]domain.ApprovalRequest,
	map[string]domain.Task, map[string]notification.Latest, error) {
	var approvalIDs, taskIDs []string
	seenTask := map[string]bool{}
	for _, n := range ns {
		if n.ApprovalID != "" {
			approvalIDs = append(approvalIDs, n.ApprovalID)
		}
		if n.TaskID != "" && !seenTask[n.TaskID] {
			seenTask[n.TaskID] = true
			taskIDs = append(taskIDs, n.TaskID)
		}
	}
	approvals, err := s.d.Approvals.ByIDs(ctx, approvalIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	tasks, err := s.d.Tasks.ByIDs(ctx, taskIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	latest, err := s.d.Inbox.LatestSeqs(ctx, taskIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	return approvals, tasks, latest, nil
}

func (s *Server) readNotification(c *gin.Context) {
	n, err := s.d.Inbox.MarkRead(writeCtx(c), c.Param("id"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, struct {
		NotificationDTO
		Unread int64 `json:"unread"`
	}{toNotificationDTO(n), s.d.Inbox.UnreadCount(c.Request.Context())})
}

func (s *Server) readAll(c *gin.Context) {
	marked := s.d.Inbox.MarkAllRead(writeCtx(c), c.Query("task_id"))
	c.JSON(http.StatusOK, gin.H{"marked": marked, "unread": s.d.Inbox.UnreadCount(c.Request.Context())})
}

func (s *Server) listApprovals(c *gin.Context) {
	as, err := s.d.Approvals.List(c.Request.Context(), c.Query("status"), c.Query("task_id"), 100)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"approvals": mapAll(as, toApprovalDTO)})
}

func (s *Server) decide(c *gin.Context, approve bool) {
	var req struct {
		TaskID string `json:"task_id"`
		Note   string `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	rec, err := s.d.Approvals.Decide(writeCtx(c), approval.Response{ID: c.Param("id"), TaskID: req.TaskID, Approve: approve, Note: req.Note})
	verdict := map[bool]string{true: "approve", false: "reject"}[approve]
	if err != nil {
		s.d.Audit.Record(c.Request.Context(), actor(c), "approval."+verdict+".refused", c.Param("id"), err.Error())
		fail(c, err)
		return
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "approval."+verdict, rec.ID, approval.Describe(rec))
	c.JSON(http.StatusOK, toApprovalDTO(rec))
}

// answer delivers the user's answers to an agent question (Claude's AskUserQuestion),
// keyed by question text.
func (s *Server) answer(c *gin.Context) {
	var req struct {
		TaskID  string            `json:"task_id"`
		Answers map[string]string `json:"answers"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	rec, err := s.d.Approvals.Answer(writeCtx(c), c.Param("id"), req.TaskID, req.Answers)
	if err != nil {
		s.d.Audit.Record(c.Request.Context(), actor(c), "approval.answer.refused", c.Param("id"), err.Error())
		fail(c, err)
		return
	}
	s.d.Audit.Record(c.Request.Context(), actor(c), "approval.answer", rec.ID, approval.Describe(rec))
	c.JSON(http.StatusOK, toApprovalDTO(rec))
}

func (s *Server) approve(c *gin.Context) { s.decide(c, true) }
func (s *Server) reject(c *gin.Context)  { s.decide(c, false) }

func (s *Server) listCommands(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"commands": s.d.Commands.List()})
}

func (s *Server) parseCommand(c *gin.Context) {
	var req struct {
		Text string `json:"text"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Text) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "text is required"})
		return
	}
	if len(req.Text) > 2000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "text is too long"})
		return
	}
	c.JSON(http.StatusOK, command.Parse(req.Text))
}

func (s *Server) executeCommand(c *gin.Context) {
	var req command.ExecuteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, err)
		return
	}
	res, err := s.d.Commands.Execute(c.Request.Context(), req, actor(c))
	if err != nil {
		fail(c, err)
		return
	}
	res.Data = commandDataDTO(res.Data)
	c.JSON(http.StatusOK, res)
}

func (s *Server) commandHistory(c *gin.Context) {
	h, err := s.d.Commands.History(c.Request.Context(), 50)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"history": mapAll(h, toCommandHistoryDTO)})
}

func (s *Server) usageSummary(c *gin.Context) {
	totals, err := s.d.Usage.Summary(c.Request.Context(), time.Time{})
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"providers": totals,
		"note": "Only provider-reported numbers are shown. Costs are not estimated when a provider does not report them."})
}

// usageAgents serves one card per installed agent, in registry order, summing the period
// asked for (?period=today|7d|all, default today; "today" starts at the host's midnight).
func (s *Server) usageAgents(c *gin.Context) {
	period, ok := usage.ParsePeriod(c.Query("period"))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "period must be today, 7d or all"})
		return
	}
	var agents []usage.AgentInfo
	for _, p := range s.d.Providers.List() { // detection is cached by the registry
		if p.Available {
			agents = append(agents, usage.AgentInfo{Provider: p.Provider, Version: p.Version})
		}
	}
	cards, err := s.d.Usage.Cards(c.Request.Context(), period, time.Now(), agents)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, cards)
}

func (s *Server) auditLog(c *gin.Context) {
	l, err := s.d.Audit.Recent(c.Request.Context(), 100)
	if err != nil {
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"audit": mapAll(l, toAuditLogDTO)})
}

// hook receives provider hook events from agent processes on this host.
func (s *Server) hook(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
	if err != nil {
		fail(c, err)
		return
	}
	d, err := s.d.Tasks.HandleHook(c.Request.Context(), c.Param("provider"), c.Param("event"), c.Query("task_id"), c.GetHeader("X-Hook-Token"), body)
	if errors.Is(err, context.Canceled) {
		return // the hook process went away while waiting; nobody reads a reply
	}
	if err != nil {
		s.d.Log.Warn("hook rejected", "provider", c.Param("provider"), "event", c.Param("event"), "err", err)
		fail(c, err)
		return
	}
	c.JSON(http.StatusOK, hookclient.Decision(d))
}
