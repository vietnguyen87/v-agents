package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// ErrWorkdirGone means the task's working directory no longer exists (for example its
// worktree was removed), so its changes cannot be shown.
var ErrWorkdirGone = errors.New("the task's working directory no longer exists")

// Where a diff's base commit came from.
const (
	BaseTaskStart   = "task_start"   // recorded when the task first started
	BaseBranchStart = "branch_start" // creation of the task's worktree branch (older tasks)
	BaseHead        = "head"         // unknown start: uncommitted changes only
)

// TaskDiff is what a task changed in its working tree since it started.
type TaskDiff struct {
	GuardedCount int `json:"guarded_count"`
	// GuardedRemovedCount is how many guarded files have GuardedKind "removed".
	GuardedRemovedCount int                    `json:"guarded_removed_count"`
	Base                string                 `json:"base"`
	BaseSource          string                 `json:"base_source"`
	Isolated            bool                   `json:"isolated"`
	Files               []workspace.FileChange `json:"files"`
	Truncated           bool                   `json:"truncated"`
	Note                string                 `json:"note,omitempty"`
}

// FileDiff is the patch of one changed file.
type FileDiff struct {
	Path      string `json:"path"`
	Patch     string `json:"patch"`
	Binary    bool   `json:"binary"`
	Truncated bool   `json:"truncated"`
}

// Diff lists the files a task changed: commits made after its base, uncommitted changes
// and untracked files. It only reads the repository.
func (lc *Lifecycle) Diff(ctx context.Context, id string) (TaskDiff, error) {
	t, err := lc.Get(ctx, id)
	if err != nil {
		return TaskDiff{}, err
	}
	tg, err := diffTarget(lc.d.Workspace, t)
	if err != nil {
		return TaskDiff{}, err
	}
	files, truncated, err := lc.d.Workspace.Changes(tg.dir, tg.base)
	if err != nil {
		return TaskDiff{}, err
	}
	d := TaskDiff{Base: tg.base, BaseSource: tg.source, Isolated: t.WorktreePath != "", Files: files, Truncated: truncated}
	if d.Files == nil {
		d.Files = []workspace.FileChange{}
	}
	if len(lc.opt.RepoGuardedPaths) > 0 {
		if name := lc.repoNameOf(ctx, t); name != "" {
			d.GuardedCount = markGuarded(d.Files, lc.opt.RepoGuardedPaths[name])
			for _, f := range d.Files {
				if f.GuardedKind == GuardedRemoved {
					d.GuardedRemovedCount++
				}
			}
		}
	}
	var notes []string
	if tg.note != "" {
		notes = append(notes, tg.note)
	}
	if !d.Isolated {
		notes = append(notes, "Not isolated: this task works directly in the repository, so changes made outside the task are included.")
	}
	d.Note = strings.Join(notes, " ")
	return d, nil
}

// Kinds of change to a guarded file. Removed or changed lines usually weaken a test;
// added lines can too, so additions-only files stay marked.
const (
	GuardedRemoved   = "removed"
	GuardedAddedOnly = "added_only"
)

func guardedKind(f workspace.FileChange) string {
	switch {
	case f.Deletions > 0, f.Binary, f.Status == "deleted", f.Status == "renamed", f.Status == "type_changed":
		return GuardedRemoved
	}
	return GuardedAddedOnly
}

func markGuarded(files []workspace.FileChange, patterns []string) int {
	count := 0
	for i := range files {
		f := &files[i]
		switch f.Status {
		case "modified", "deleted", "renamed", "type_changed":
		default:
			continue
		}
		for _, pattern := range patterns {
			if matchGuard(pattern, f.Path) || (f.Status == "renamed" && f.OldPath != "" && matchGuard(pattern, f.OldPath)) {
				f.Guarded = true
				f.GuardedKind = guardedKind(*f)
				count++
				break
			}
		}
	}
	return count
}

// matchGuard tracks which path prefixes match after each validated glob component.
// A whole ** can consume zero or more components without recursive backtracking.
func matchGuard(pattern, name string) bool {
	parts := strings.Split(name, "/")
	matched := make([]bool, len(parts)+1)
	matched[0] = true
	for _, glob := range strings.Split(pattern, "/") {
		if glob == "**" {
			for i := range parts {
				matched[i+1] = matched[i+1] || matched[i]
			}
			continue
		}
		for i := len(parts) - 1; i >= 0; i-- {
			ok, _ := path.Match(glob, parts[i])
			matched[i+1] = matched[i] && ok
		}
		matched[0] = false
	}
	return matched[len(parts)]
}

// DiffFile returns the patch of one changed file; a path that did not change is refused,
// so this never reads files the diff would not list. Each file read is audited as
// task.diff_view (the file list is not: it loads on every sheet open), so how often diffs
// are read on the phone can be counted.
func (lc *Lifecycle) DiffFile(ctx context.Context, id, path, actor string) (FileDiff, error) {
	t, err := lc.Get(ctx, id)
	if err != nil {
		return FileDiff{}, err
	}
	tg, err := diffTarget(lc.d.Workspace, t)
	if err != nil {
		return FileDiff{}, err
	}
	f, err := lc.d.Workspace.FindChange(tg.dir, tg.base, path)
	if err != nil {
		return FileDiff{}, err
	}
	patch, binary, truncated, err := lc.d.Workspace.FilePatch(tg.dir, tg.base, f)
	if err != nil {
		return FileDiff{}, err
	}
	lc.d.Audit.Record(ctx, actor, "task.diff_view", t.ID, "path="+f.Path)
	return FileDiff{Path: f.Path, Patch: patch, Binary: binary, Truncated: truncated}, nil
}

type target struct{ dir, base, source, note string }

// diffTarget resolves the work tree root and the base of a task's diff: the commit recorded
// at the task's first launch, else (older worktree tasks) the commit its branch was created
// at, else the current HEAD. A recorded base that no longer exists falls through, with a note.
func diffTarget(ws GitFacts, t domain.Task) (target, error) {
	if t.WorkingDir == "" {
		return target{}, fmt.Errorf("%w: the task has no working directory", ErrInvalidState)
	}
	if _, err := os.Stat(t.WorkingDir); err != nil {
		return target{}, ErrWorkdirGone
	}
	dir, err := ws.Toplevel(t.WorkingDir)
	if err != nil {
		return target{}, fmt.Errorf("%w: the working directory is not a git repository", ErrInvalidState)
	}
	tg := target{dir: dir}
	if t.BaseCommit != "" {
		if ws.ObjectExists(dir, t.BaseCommit) {
			tg.base, tg.source = t.BaseCommit, BaseTaskStart
			return tg, nil
		}
		tg.note = "The commit this task started from no longer exists (history rewritten?)."
	}
	if t.WorktreePath != "" && t.Branch != "" {
		if start, err := ws.BranchStart(dir, t.Branch); err == nil && ws.ObjectExists(dir, start) {
			tg.base, tg.source = start, BaseBranchStart
			return tg, nil
		}
	}
	tg.source = BaseHead
	tg.note = strings.TrimSpace(tg.note + " Only uncommitted changes are shown: the task's starting commit is unknown.")
	if head, err := ws.HeadCommit(dir); err == nil {
		tg.base = head
	} else {
		tg.base = ws.EmptyTree(dir)
	}
	return tg, nil
}
