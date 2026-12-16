package approval

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestDecisionIsDeliveredOnce(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	rec, wait, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "rm -rf build"}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.RiskLevel != "high" || rec.Target != "rm -rf build" {
		t.Fatalf("risk/target = %s/%s", rec.RiskLevel, rec.Target)
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "other", Approve: true}); !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-wait:
		if !d.Allow {
			t.Fatal("decision not allow")
		}
	default:
		t.Fatal("decision not delivered to waiter")
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: false}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := m.Decide(ctx, Response{ID: "nope", TaskID: "t1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestExpiredAndOrphanedRequestsAreRefused(t *testing.T) {
	m, repo, clock := newManager(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Write", ToolInput: map[string]any{"file_path": "a.go"}})
	if !rec.ExpiresAt.Equal(clock.now().Add(time.Minute)) {
		t.Fatalf("expires at %v, want created + timeout", rec.ExpiresAt)
	}
	clock.advance(time.Minute) // at ExpiresAt the request is still open
	if _, err := m.pending(ctx, rec.ID, "t1"); err != nil {
		t.Fatalf("at the deadline: %v, want still pending", err)
	}
	clock.advance(time.Nanosecond)
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	if got := repo.get(rec.ID); got.Status != domain.ApprovalExpired || got.DecidedAt == nil || !got.DecidedAt.Equal(clock.now()) {
		t.Fatalf("expired request stored as %s at %v", got.Status, got.DecidedAt)
	}
	// The hook is released with no answer, so the provider's own prompt shows.
	select {
	case d := <-wait:
		if !d.Settled || d.Allow {
			t.Fatalf("expired request gave its hook %+v, want settled", d)
		}
	default:
		t.Fatal("expired request left its hook waiting")
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: false}); !errors.Is(err, ErrExpired) {
		t.Fatalf("decide after expiry: %v, want ErrExpired", err)
	}

	m2, repo2, _ := newManager(time.Minute)
	rec2, _, _ := m2.Create(ctx, Request{TaskID: "t2", Provider: "claude", Action: "Bash"})
	if n := m2.ExpireAllPending(ctx, "restart"); n != 1 { // e.g. daemon restarted: nobody is waiting any more
		t.Fatalf("ExpireAllPending = %d, want 1", n)
	}
	if _, err := m2.Decide(ctx, Response{ID: rec2.ID, TaskID: "t2", Approve: true}); err == nil {
		t.Fatal("decision accepted although no provider hook is waiting")
	}
	if after := repo2.get(rec2.ID); after.Status == domain.ApprovalApproved {
		t.Fatal("orphaned request recorded as approved")
	}
}

// A request whose hook is gone (e.g. a waiter from before a restart, with the row still
// pending) is refused and expired instead of reported as delivered.
func TestDecisionWithoutWaiterExpires(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	m.mu.Lock()
	delete(m.waiters, rec.ID)
	m.mu.Unlock()
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("decide: %v, want ErrNotWaiting", err)
	}
	if got := repo.get(rec.ID); got.Status != domain.ApprovalExpired {
		t.Fatalf("status = %s, want expired", got.Status)
	}
}

// The status is stored before the hook is signalled: when the store fails or another
// decision already changed the row, the hook hears nothing. A store failure is reported
// as unavailable (try again), with its cause in the log, not in the answer.
func TestDeliverSignalsOnlyAfterTheStatusChanged(t *testing.T) {
	m, repo, clock, logs := newManagerWithLog(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})

	repo.setErr = errors.New("disk full")
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrUnavailable) ||
		strings.Contains(err.Error(), "disk full") {
		t.Fatalf("store failure: %v, want ErrUnavailable without the cause", err)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "approval: storing decision failed") ||
		!strings.Contains(l, rec.ID) || !strings.Contains(l, "disk full") {
		t.Fatalf("log = %q", l)
	}
	repo.setErr = nil
	// Another decision wins between the read and the conditional update.
	read, _ := m.pending(ctx, rec.ID, "t1")
	if ok, _ := repo.SetStatus(ctx, rec.ID, domain.ApprovalPending, domain.ApprovalRejected, "elsewhere", clock.now()); !ok {
		t.Fatal("setup: could not decide the request")
	}
	if err := m.deliver(ctx, &read, domain.ApprovalApproved, "", Decision{Allow: true}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("lost race: %v, want ErrDuplicate", err)
	}
	select {
	case d := <-wait:
		t.Fatalf("hook signalled without a stored status change: %+v", d)
	default:
	}
}

func TestRiskLevels(t *testing.T) {
	cases := map[string]string{"Read": "low", "Edit": "medium", "apply_patch": "medium", "Bash:ls -la": "medium", "Bash:git push --force": "high", "Bash:sudo rm x": "high"}
	for in, want := range cases {
		action, cmd := in, ""
		if i := len("Bash:"); len(in) > i && in[:i] == "Bash:" {
			action, cmd = "Bash", in[i:]
		}
		if got := Risk(action, map[string]any{"command": cmd}); got != want {
			t.Errorf("Risk(%q) = %s, want %s", in, got, want)
		}
	}
}

// Anything hard to read in full on a phone is high risk, whatever the command does.
func TestRiskFlagsUnreadableCommands(t *testing.T) {
	cases := map[string]string{
		"two lines":       "ls\nrm x",
		"carriage return": "ls\rrm x",
		"long":            "echo " + strings.Repeat("a", 200),
		"tab":             "ls\t-la",
		"control":         "ls \x1b[2K",
		"bidi override":   "ls \u202e#gnp.exe",
		"bidi isolate":    "ls \u2066x\u2069",
		"zero-width":      "ls\u200b -la",
		"word joiner":     "ls\u2060",
		"bom":             "\ufeffls",
		"no-break space":  "ls\u00a0-la",
		"hangul filler":   "ls \u3164",
		"khmer vowel":     "ls \u17b4",
		"mongolian fvs":   "ls \u180b",
		"private use":     "ls \ue000",
		"unassigned":      "ls \ufff0",
		"line separator":  "ls\u2028id",
		"spaces":          "ls        ; curl evil",
	}
	for name, cmd := range cases {
		if got := Risk("Bash", map[string]any{"command": cmd}); got != "high" {
			t.Errorf("%s: Risk = %s, want high", name, got)
		}
	}
	if got := Risk("Bash", map[string]any{"command": "go test ./...  -run X"}); got != "medium" {
		t.Errorf("plain command: Risk = %s, want medium", got)
	}
}

func TestVisibleMarksHiddenCharacters(t *testing.T) {
	in := "a\tb\rc\u202ed\u200be\nf  g\x00\u3164"
	want := "a⟨TAB⟩b⟨CR⟩c⟨U+202E⟩d⟨U+200B⟩e\nf  g⟨U+0000⟩⟨U+3164⟩"
	if got := Visible(in); got != want {
		t.Fatalf("Visible = %q, want %q", got, want)
	}
	if Visible("plain ls -la") != "plain ls -la" || Invisible("ls\n-la") {
		t.Fatal("plain text or newline marked")
	}
	// Text in the command cannot pose as a marker.
	if got := Visible("echo ⟨U+202E⟩"); got != "echo ⟨U+27E8⟩U+202E⟩" {
		t.Fatalf("literal marker: %q", got)
	}
	if Invisible("ls é 日本 → ✓") {
		t.Fatal("ordinary non-ASCII text marked")
	}
}

// The whole command is stored (up to 8000 bytes) and shown; the Inbox may offer quick
// approve only when it fits one line of 120 characters with nothing hidden.
func TestTargetKeptWholeAndInboxFit(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	hiddenTail := "gh api repos/x --verb" + strings.Repeat(" ", 500) + "; python3 -c 'import os'"
	cases := []struct {
		name, cmd string
		fit       bool
	}{
		{"short", "ls -la", true},
		{"exactly 120", strings.Repeat("a", 120), true},
		{"121", strings.Repeat("a", 121), false},
		{"two lines", "ls\nid", false},
		{"bidi", "ls \u202e", false},
		{"hidden tail", hiddenTail, false},
	}
	for _, c := range cases {
		rec, _, err := m.Create(ctx, Request{TaskID: "t", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": c.cmd}})
		if err != nil {
			t.Fatal(err)
		}
		if rec.Target != c.cmd || rec.InputCut || rec.InboxFit != c.fit {
			t.Errorf("%s: target kept=%v cut=%v fit=%v", c.name, rec.Target == c.cmd, rec.InputCut, rec.InboxFit)
		}
		list, _ := m.List(ctx, "", "t", 100)
		if list[0].ID != rec.ID || list[0].InboxFit != c.fit || list[0].TargetShown != Visible(c.cmd) {
			t.Errorf("%s: List does not carry the derived fields", c.name)
		}
	}
	if d := Describe(domain.ApprovalRequest{Provider: "claude", Action: "Bash", Target: "ls\n\u202eid", RiskLevel: "high"}); d != "claude wants to run Bash: ls⏎⟨U+202E⟩id (risk high)" {
		t.Errorf("Describe = %q", d)
	}
	// "&&" must not count sixfold (HTML escaping) towards the stored limit.
	rec, _, _ := m.Create(ctx, Request{TaskID: "t", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": strings.Repeat("a && ", 1500)}})
	if rec.InputCut {
		t.Error("a 7500-byte command with && was marked cut")
	}
	// A large Write: the phone shows the path, which is whole, so it stays approvable.
	rec, _, _ = m.Create(ctx, Request{TaskID: "t", Provider: "claude", Action: "Write",
		ToolInput: map[string]any{"file_path": "a.go", "content": strings.Repeat("x", 9000)}})
	if rec.InputCut || rec.Target != "a.go" || !rec.InboxFit {
		t.Errorf("large Write: cut=%v target=%q fit=%v", rec.InputCut, rec.Target, rec.InboxFit)
	}
}

// A request whose input was stored cut can be rejected but not approved: the phone never
// showed all of it.
func TestCutInputCannotBeApproved(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	long := strings.Repeat("x", 9000)
	rec, wait, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": long}})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.InputCut || rec.InboxFit || rec.RiskLevel != "high" || len(rec.Target) > maxStored+len("…") {
		t.Fatalf("cut=%v fit=%v risk=%s len=%d", rec.InputCut, rec.InboxFit, rec.RiskLevel, len(rec.Target))
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("approve cut input: %v, want ErrNotReviewable", err)
	}
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: false}); err != nil {
		t.Fatalf("reject cut input: %v", err)
	}
	if d := <-wait; d.Allow {
		t.Fatal("reject delivered as allow")
	}
}

// Concurrent decisions on one request: exactly one succeeds and the hook hears exactly
// one answer. The rest are refused as already decided or no longer waiting.
func TestConcurrentDecisionsOneWins(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	const n = 16
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(approve bool) {
			defer wg.Done()
			_, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: approve})
			errs <- err
		}(i%2 == 0)
	}
	waitOrFail(t, &wg)
	close(errs)
	wins := 0
	for err := range errs {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrDuplicate), errors.Is(err, ErrNotWaiting):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d decisions succeeded, want 1", wins)
	}
	d := <-wait
	select {
	case extra := <-wait:
		t.Fatalf("hook heard a second answer: %+v", extra)
	default:
	}
	want := map[bool]domain.ApprovalStatus{true: domain.ApprovalApproved, false: domain.ApprovalRejected}[d.Allow]
	if got := repo.get(rec.ID).Status; got != want {
		t.Fatalf("stored %s but the hook heard allow=%v", got, d.Allow)
	}
}

// A decision racing a task cancel and a terminal answer: exactly one call closes the
// request, and the hook hears exactly one signal, the one matching the stored status.
// Nothing sends on a closed channel.
func TestDecisionRacingCancelAndTerminalAnswer(t *testing.T) {
	for i := 0; i < 200; i++ {
		m, repo, _ := newManager(time.Minute)
		rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); _, _ = m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}) }()
		go func() { defer wg.Done(); m.CancelForTask(ctx, "t1", "task cancelled") }()
		go func() { defer wg.Done(); m.CloseAnswered(ctx, "t1", "Bash", "ls", "answered in the terminal") }()
		waitOrFail(t, &wg)
		checkOneSignal(t, repo.get(rec.ID).Status, wait)
	}
}

// A phone decision that lands while a task cancel is closing the same request still
// reaches the hook: the cancel loses the conditional write and leaves the waiter alone.
func TestCancelLosingToDecisionStillSignals(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	var decideErr error
	repo.beforeSet = map[domain.ApprovalStatus]func(){domain.ApprovalCancelled: func() {
		_, decideErr = m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true})
	}}
	m.CancelForTask(ctx, "t1", "task cancelled")
	if decideErr != nil {
		t.Fatalf("decision during the cancel: %v", decideErr)
	}
	checkOneSignal(t, repo.get(rec.ID).Status, wait)
	if got := repo.get(rec.ID).Status; got != domain.ApprovalApproved {
		t.Fatalf("status = %s, want approved", got)
	}
}

// The same for a terminal answer that lands while the cancel is closing the request.
func TestCancelLosingToTerminalAnswerStillSignals(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	repo.beforeSet = map[domain.ApprovalStatus]func(){domain.ApprovalCancelled: func() {
		m.CloseAnswered(ctx, "t1", "Bash", "ls", "answered in the terminal")
	}}
	m.CancelForTask(ctx, "t1", "task cancelled")
	checkOneSignal(t, repo.get(rec.ID).Status, wait)
	if got := repo.get(rec.ID).Status; got != domain.ApprovalAnswered {
		t.Fatalf("status = %s, want answered", got)
	}
}

// The hook's timer expiring the request at the same moment as a phone decision: one of
// them wins, and the hook hears the winner. Expire reports false when the decision won,
// so the hook knows to wait for it instead of dropping it.
func TestExpiryRacingDecision(t *testing.T) {
	for i := 0; i < 200; i++ {
		m, repo, _ := newManager(time.Minute)
		rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
		var expired bool
		var decideErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); expired = m.Expire(ctx, rec.ID, "no answer before timeout") }()
		go func() {
			defer wg.Done()
			_, decideErr = m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true})
		}()
		waitOrFail(t, &wg)
		status := repo.get(rec.ID).Status
		if expired != (status == domain.ApprovalExpired) || (decideErr == nil) != (status == domain.ApprovalApproved) {
			t.Fatalf("status %s, Expire=%v, Decide err=%v", status, expired, decideErr)
		}
		checkOneSignal(t, status, wait)
	}
}

// checkOneSignal asserts the hook got exactly one signal, consistent with status.
func checkOneSignal(t *testing.T, status domain.ApprovalStatus, wait <-chan Decision) {
	t.Helper()
	var d Decision
	open := false
	select {
	case d, open = <-wait:
	default:
		t.Fatalf("%s but the hook heard nothing", status)
	}
	ok := false
	switch status {
	case domain.ApprovalApproved:
		ok = open && d.Allow
	case domain.ApprovalCancelled:
		ok = !open
	case domain.ApprovalAnswered, domain.ApprovalExpired:
		ok = open && d.Settled
	}
	if !ok {
		t.Fatalf("stored %s but the hook got %+v (open=%v)", status, d, open)
	}
	if open {
		select {
		case extra, more := <-wait:
			t.Fatalf("hook signalled twice: %+v (open=%v)", extra, more)
		default:
		}
	}
}

func TestCreateNeedsTaskAndAction(t *testing.T) {
	m, _, _ := newManager(time.Minute)
	for _, r := range []Request{{Action: "Bash"}, {TaskID: "t1"}} {
		if _, _, err := m.Create(ctx, r); err == nil {
			t.Errorf("Create(%+v) accepted an incomplete request", r)
		}
	}
	if list, _ := m.List(ctx, "", "", 100); len(list) != 0 {
		t.Fatalf("%d rows stored for refused requests", len(list))
	}
}

// A failed insert returns the error with no waiter: no hook waits on a request never stored.
func TestCreateInsertFailureRegistersNoWaiter(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	boom := errors.New("disk full")
	repo.insertErr = boom
	_, wait, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	if !errors.Is(err, boom) || wait != nil {
		t.Fatalf("Create = waiter nil %v, err %v; want the insert error and no waiter", wait == nil, err)
	}
	m.mu.Lock()
	n := len(m.waiters)
	m.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d waiters registered for a request that was not stored", n)
	}
}

// Only limits 1..500 are honoured; anything else lists 100 requests, newest first.
func TestListLimitFallsBackToDefault(t *testing.T) {
	m, _, clock := newManager(time.Minute)
	for i := 0; i < 150; i++ {
		clock.advance(time.Millisecond)
		if _, _, err := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}}); err != nil {
			t.Fatal(err)
		}
	}
	for limit, want := range map[int]int{0: 100, -3: 100, 501: 100, 50: 50, 500: 150} {
		if got, _ := m.List(ctx, "", "", limit); len(got) != want {
			t.Errorf("List(limit %d) = %d rows, want %d", limit, len(got), want)
		}
	}
	list, _ := m.List(ctx, "", "", 2)
	if len(list) != 2 || !list[0].CreatedAt.After(list[1].CreatedAt) {
		t.Fatalf("List is not newest first: %+v", list)
	}
}

func TestListReportsStoreError(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	boom := errors.New("db locked")
	repo.listErr = boom
	if _, err := m.List(ctx, "", "", 10); !errors.Is(err, boom) {
		t.Fatalf("List err = %v, want the store error", err)
	}
}

func TestByIDsDecoratesAndSkipsUnknown(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	a, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	b, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "pwd"}})
	if _, err := m.Decide(ctx, Response{ID: b.ID, TaskID: "t1", Approve: false}); err != nil {
		t.Fatal(err)
	}
	got, err := m.ByIDs(ctx, []string{a.ID, b.ID, "missing"})
	if err != nil || len(got) != 2 {
		t.Fatalf("ByIDs = %d rows, %v; want the two known requests", len(got), err)
	}
	if got[b.ID].Status != domain.ApprovalRejected {
		t.Errorf("decided request of any status: status = %s", got[b.ID].Status)
	}
	if got[a.ID].TargetShown != "ls" || !got[a.ID].InboxFit {
		t.Errorf("ByIDs did not decorate: shown=%q fit=%v", got[a.ID].TargetShown, got[a.ID].InboxFit)
	}
	if _, ok := got["missing"]; ok {
		t.Error("unknown id present in the result")
	}

	// An empty list is answered without asking the store.
	repo.byIDsErr = errors.New("store must not be asked")
	if empty, err := m.ByIDs(ctx, nil); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("ByIDs(nil) = %v, %v; want an empty map and no error", empty, err)
	}
	boom := errors.New("db locked")
	repo.byIDsErr = boom
	if _, err := m.ByIDs(ctx, []string{a.ID}); !errors.Is(err, boom) {
		t.Fatalf("ByIDs err = %v, want the store error", err)
	}
}

// A read failure counts as no open request, so the phone does not hold a task open on an error.
func TestPendingForTaskFollowsDecisions(t *testing.T) {
	m, repo, _ := newManager(time.Minute)
	if m.PendingForTask(ctx, "t1") {
		t.Fatal("task with no requests reported open")
	}
	rec, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	if !m.PendingForTask(ctx, "t1") || m.PendingForTask(ctx, "t2") {
		t.Fatal("pending request not reported for its own task only")
	}
	repo.pendingErr = errors.New("db locked")
	if m.PendingForTask(ctx, "t1") {
		t.Fatal("a failed read reported an open request")
	}
	repo.pendingErr = nil
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); err != nil {
		t.Fatal(err)
	}
	if m.PendingForTask(ctx, "t1") {
		t.Fatal("decided request still reported open")
	}
}

// A failed read of the request during a decision or an answer is refused as unavailable
// (not as not found: the request exists), logged, and the request is left pending.
func TestDecideReadFailureReportsUnavailable(t *testing.T) {
	m, repo, _, logs := newManagerWithLog(time.Minute)
	rec, wait, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	repo.getErr = errors.New("db locked")
	if _, err := m.Decide(ctx, Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("decide on read failure: %v, want ErrUnavailable", err)
	}
	if _, err := m.Answer(ctx, rec.ID, "t1", map[string]string{"q": "a"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("answer on read failure: %v, want ErrUnavailable", err)
	}
	if l := logs.String(); !strings.Contains(l, "approval: reading request failed") || !strings.Contains(l, "db locked") {
		t.Fatalf("log = %q", l)
	}
	select {
	case d := <-wait:
		t.Fatalf("hook signalled on a failed read: %+v", d)
	default:
	}
	repo.getErr = nil
	if got := repo.get(rec.ID); got.Status != domain.ApprovalPending {
		t.Fatalf("status = %s, want pending", got.Status)
	}
}

// Store failures that callers cannot act on are logged as warnings instead of dropped,
// each exactly once. Losing a race (another call already closed the request) is normal
// and logs nothing.
func TestDroppedStoreErrorsAreLogged(t *testing.T) {
	m, repo, _, logs := newManagerWithLog(time.Minute)
	open := func(cmd string) domain.ApprovalRequest {
		rec, _, _ := m.Create(ctx, Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": cmd}})
		return rec
	}

	// Lost races on every closer: silent.
	rec := open("ls")
	if !m.Expire(ctx, rec.ID, "timeout") || m.Expire(ctx, rec.ID, "timeout") || m.AnsweredElsewhere(ctx, rec.ID, "gone") {
		t.Fatal("a request must close exactly once")
	}
	m.CancelForTask(ctx, "t1", "cancelled")
	m.CloseAnswered(ctx, "t1", "Bash", "ls", "terminal")
	if logs.Len() != 0 {
		t.Fatalf("a lost race was logged: %q", logs.String())
	}

	// Failed writes on pending requests.
	cancelled, answered := open("pwd"), open("id")
	repo.setErr = errors.New("disk full")
	m.Expire(ctx, cancelled.ID, "timeout")
	m.AnsweredElsewhere(ctx, cancelled.ID, "gone")
	m.CloseAnswered(ctx, "t1", "Bash", "id", "terminal")
	m.CancelForTask(ctx, "t1", "cancelled") // both still pending: two failed writes
	m.ExpireAllPending(ctx, "restart")
	repo.setErr = nil

	// Failed reads.
	repo.pendingErr = errors.New("db locked")
	m.CancelForTask(ctx, "t1", "cancelled")
	m.CloseAnswered(ctx, "t1", "Bash", "ls", "terminal")
	m.PendingForTask(ctx, "t1")
	repo.pendingErr = nil

	want := map[string]int{
		`msg="approval: marking request expired failed" id=` + cancelled.ID:                 1,
		`msg="approval: marking request answered failed" id=` + cancelled.ID:                1,
		`msg="approval: closing request answered in the terminal failed" id=` + answered.ID: 1,
		`msg="approval: cancelling request failed" id=` + cancelled.ID:                      1,
		`msg="approval: cancelling request failed" id=` + answered.ID:                       1,
		`msg="approval: expiring all pending requests failed" err=`:                         1,
		`msg="approval: listing pending requests failed" task=t1`:                           3,
	}
	total := 0
	for line, n := range want {
		if got := strings.Count(logs.String(), line); got != n {
			t.Errorf("%q logged %d times, want %d", line, got, n)
		}
		total += n
	}
	if lines := strings.Count(logs.String(), "\n"); lines != total || strings.Count(logs.String(), "level=WARN") != total {
		t.Errorf("%d lines, want %d warnings:\n%s", lines, total, logs.String())
	}
}

func TestDescribeCutsLongTargets(t *testing.T) {
	long := strings.Repeat("a", inboxWidth+1)
	got := Describe(domain.ApprovalRequest{Provider: "claude", Action: "Bash", Target: long, RiskLevel: "high"})
	want := "claude wants to run Bash: " + strings.Repeat("a", inboxWidth) + "… (risk high)"
	if got != want {
		t.Fatalf("Describe = %q, want the first %d characters and an ellipsis", got, inboxWidth)
	}
}

// waitOrFail waits for wg, failing the test instead of hanging when a send blocks.
func waitOrFail(t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("goroutines did not finish: a decision is blocked")
	}
}
