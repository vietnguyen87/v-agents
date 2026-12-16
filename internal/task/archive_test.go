package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// finishedWorktreeTask stores a COMPLETED task whose worktree exists, as after a run.
func finishedWorktreeTask(t *testing.T, m *Manager, id, repo string) domain.Task {
	t.Helper()
	wt, branch, err := wsOf(m).CreateWorktree(repo, id, "")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt, ".env"), []byte("TOKEN=main\n"), 0o600) // copied at launch
	now := time.Now().UTC()
	tk := domain.Task{ID: id, Title: "T " + id, Provider: "mock", Category: "coding", Mode: agent.ModeInteractive,
		Isolation: "worktree", RepoPath: repo, WorkingDir: wt, WorktreePath: wt, Branch: branch,
		BaseCommit: gitT(t, repo, "rev-parse", "HEAD"), Status: domain.StatusCompleted, StartedAt: &now,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	worldOf(m).putTask(tk)
	return tk
}

func branchExists(t *testing.T, repo, branch string) bool {
	t.Helper()
	return exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil
}

func TestArchiveRemovesACleanWorktree(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, bus, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0001-clean", repo)
	res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Archived || res.WorktreeRemovedAt == nil || res.Worktree == nil || !res.Worktree.Removed || !res.Worktree.BranchDeleted {
		t.Fatalf("got %+v / %+v", res.Task, res.Worktree)
	}
	if _, err := os.Stat(tk.WorktreePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("worktree folder still there")
	}
	if branchExists(t, repo, tk.Branch) {
		t.Fatal("empty branch kept")
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, tk.ID); len(w) != 0 {
		t.Fatalf("unexpected warning %+v", w)
	}
	if a := worldOf(m).auditsOf("task.archive"); len(a) != 1 || a[0].Target != tk.ID || !strings.Contains(a[0].Detail, "worktree=removed branch=deleted") {
		t.Fatalf("audit %+v", a)
	}
}

func TestArchiveKeepsUnconfirmedLossesThenRemovesOnConfirmation(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, bus, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0002-loss", repo)
	os.MkdirAll(filepath.Join(tk.WorktreePath, "plans"), 0o700)
	os.WriteFile(filepath.Join(tk.WorktreePath, "plans", "r.md"), []byte("report\n"), 0o600)

	res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{})
	if err != nil || !res.Archived || res.Worktree.Removed || res.Worktree.KeptReason != KeptUnconfirmed {
		t.Fatalf("got %+v / %+v, %v", res.Task, res.Worktree, err)
	}
	if _, err := os.Stat(filepath.Join(tk.WorktreePath, "plans", "r.md")); err != nil {
		t.Fatal("report lost")
	}
	w := eventsOf(t, bus, event.WorktreeWarning, tk.ID)
	if len(w) != 1 || !strings.Contains(w[0].Payload, `"kind":"worktree_kept"`) {
		t.Fatalf("want one worktree_kept warning, got %+v", w)
	}
	if d, _ := payloadOf(t, w[0])["detail"].(string); !strings.Contains(d, "plans/ — 1 files") {
		t.Fatalf("warning detail %q", d)
	}

	// A stale confirmation is refused with the current preview; nothing is removed.
	_, err = m.RemoveWorktree(context.Background(), tk.ID, "tester", "stale")
	var pe *PreviewError
	if !errors.As(err, &pe) || !errors.Is(err, workspace.ErrPreviewChanged) || len(pe.Preview.Losses) != 1 {
		t.Fatalf("stale hash: %v", err)
	}
	if _, err := m.RemoveWorktree(context.Background(), tk.ID, "tester", ""); !errors.As(err, &pe) {
		t.Fatalf("no confirmation: %v", err)
	}
	res, err = m.RemoveWorktree(context.Background(), tk.ID, "tester", pe.Preview.LossHash)
	if err != nil || !res.Worktree.Removed || res.WorktreeRemovedAt == nil {
		t.Fatalf("confirmed removal: %+v %v", res.Worktree, err)
	}
	if _, err := m.RemoveWorktree(context.Background(), tk.ID, "tester", ""); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second removal: %v", err)
	}
}

func TestArchiveWithConfirmation(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, _, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0003-conf", repo)
	os.WriteFile(filepath.Join(tk.WorktreePath, ".env"), []byte("TOKEN=edited\n"), 0o600)
	p, err := m.WorktreePreview(context.Background(), tk.ID)
	if err != nil || len(p.Losses) != 1 {
		t.Fatalf("preview %+v %v", p, err)
	}
	// Stale hash: refused, and the task is not archived.
	_, err = m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{RemoveWorktree: true, LossHash: "stale"})
	if !errors.Is(err, workspace.ErrPreviewChanged) {
		t.Fatalf("stale hash: %v", err)
	}
	if got, _ := m.Get(context.Background(), tk.ID); got.Archived {
		t.Fatal("archived despite the refused confirmation")
	}
	res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{RemoveWorktree: true, LossHash: p.LossHash})
	if err != nil || !res.Archived || !res.Worktree.Removed {
		t.Fatalf("got %+v %v", res.Worktree, err)
	}
}

func TestArchiveKeepsABlockedWorktreeEvenWhenAskedToRemove(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, bus, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0004-blck", repo)
	os.WriteFile(filepath.Join(tk.WorktreePath, "untracked.txt"), []byte("u\n"), 0o600)
	p, _ := m.WorktreePreview(context.Background(), tk.ID)
	res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{RemoveWorktree: true, LossHash: p.LossHash})
	if err != nil || !res.Archived || res.Worktree.Removed || res.Worktree.KeptReason != KeptBlockers {
		t.Fatalf("got %+v / %+v, %v", res.Task, res.Worktree, err)
	}
	if _, err := os.Stat(filepath.Join(tk.WorktreePath, "untracked.txt")); err != nil {
		t.Fatal("untracked file lost")
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, tk.ID); len(w) != 1 {
		t.Fatalf("want one worktree_kept warning, got %+v", w)
	}
	if _, err := m.RemoveWorktree(context.Background(), tk.ID, "tester", p.LossHash); !errors.Is(err, workspace.ErrRemovalBlocked) {
		t.Fatalf("explicit removal of a blocked worktree: %v", err)
	}
}

func TestWorktreeBusyRefusesStartResumeAndArchive(t *testing.T) {
	repo := ignoredRepo(t, "")
	m, _, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0005-busy", repo)
	m.wtBusy = map[string]bool{tk.ID: true}
	if _, err := m.Resume(context.Background(), tk.ID, "tester"); !errors.Is(err, ErrWorktreeBusy) {
		t.Fatalf("resume: %v", err)
	}
	if _, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{}); !errors.Is(err, ErrWorktreeBusy) {
		t.Fatalf("archive: %v", err)
	}
	if _, err := m.RemoveWorktree(context.Background(), tk.ID, "tester", ""); !errors.Is(err, ErrWorktreeBusy) {
		t.Fatalf("remove: %v", err)
	}
	created := addWorktreeTask(t, m, "arch0006-busy", repo, domain.StatusCreated)
	m.wtBusy[created.ID] = true
	if _, err := m.Start(context.Background(), created.ID, "tester"); !errors.Is(err, ErrWorktreeBusy) {
		t.Fatalf("start: %v", err)
	}
}

func TestResumeRecreatesARemovedWorktree(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, _, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0007-rsme", repo)
	if res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{}); err != nil || !res.Worktree.Removed {
		t.Fatalf("archive: %+v %v", res.Worktree, err)
	}
	// The launch fails (no tmux), but the worktree is back and recorded as present.
	if _, err := m.Resume(context.Background(), tk.ID, "tester"); err == nil {
		t.Fatal("launch should fail without tmux")
	}
	got, _ := m.Get(context.Background(), tk.ID)
	if got.WorktreeRemovedAt != nil || got.WorkingDir != tk.WorktreePath {
		t.Fatalf("task after resume: %+v", got)
	}
	if body, err := os.ReadFile(filepath.Join(tk.WorktreePath, ".env")); err != nil || string(body) != "TOKEN=main\n" {
		t.Fatalf(".env not copied again: %q %v", body, err)
	}
	if b := gitT(t, tk.WorktreePath, "rev-parse", "--abbrev-ref", "HEAD"); b != tk.Branch {
		t.Fatalf("restored on %s", b)
	}
}

func TestArchiveWithoutWorktreeIsUnchanged(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "plain", domain.StatusCompleted)
	res, err := m.Archive(context.Background(), "plain", "tester", ArchiveOptions{})
	if err != nil || !res.Archived || res.Worktree != nil {
		t.Fatalf("got %+v %v", res, err)
	}
	addHookTask(t, m, "active", domain.StatusRunning)
	if _, err := m.Archive(context.Background(), "active", "tester", ArchiveOptions{}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("active task archived: %v", err)
	}
}

func TestArchiveKeepsTheWorktreeWhenTheUserSaysSo(t *testing.T) {
	repo := ignoredRepo(t, ".env\n")
	m, bus, _ := newWorktreeManager(t, repo)
	tk := finishedWorktreeTask(t, m, "arch0008-keep", repo) // nothing to lose
	res, err := m.Archive(context.Background(), tk.ID, "tester", ArchiveOptions{KeepWorktree: true})
	if err != nil || !res.Archived || res.Worktree == nil || res.Worktree.KeptReason != KeptByUser || res.WorktreeRemovedAt != nil {
		t.Fatalf("got %+v / %+v, %v", res.Task, res.Worktree, err)
	}
	if _, err := os.Stat(tk.WorktreePath); err != nil {
		t.Fatal("worktree removed despite keep")
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, tk.ID); len(w) != 0 {
		t.Fatalf("a kept-by-choice worktree needs no warning: %+v", w)
	}
}
