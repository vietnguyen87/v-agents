package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

var (
	// ErrRemovalBlocked means the worktree cannot be removed: see the preview's blockers.
	ErrRemovalBlocked = errors.New("the worktree cannot be removed")
	// ErrPreviewChanged means what removal would delete is no longer what was confirmed.
	ErrPreviewChanged = errors.New("what removing the worktree would delete has changed")
)

// Budgets of one preview: how many ignored files it compares with the main checkout, and
// how many bytes it reads to do so. An entry over either is "too large to compare".
// Variables so tests can lower them.
var (
	maxPreviewFiles       = 20000
	maxPreviewBytes int64 = 512 << 20
)

// NoLossHash is the loss hash of a worktree whose removal deletes nothing: confirming it
// means "remove only if nothing would be lost".
var NoLossHash = lossHash(nil, nil)

// maxListedPaths caps the paths a blocker lists.
const maxListedPaths = 50

// Blocker kinds: removal is impossible until the user deals with them.
const (
	BlockLocation    = "location"      // not a registered worktree inside the worktree folder
	BlockUncommitted = "uncommitted"   // modified or untracked files (git refuses anyway)
	BlockDetached    = "detached_head" // commits reachable only from a detached HEAD
)

// Loss kinds: what removal deletes for good.
const (
	LossIgnored  = "ignored_files"        // ignored files that differ from (or are missing in) the main checkout
	LossNested   = "nested_repository"    // a repository inside the worktree
	LossTooLarge = "too_large_to_compare" // more ignored files than one preview compares
	LossReflog   = "reflog_commits"       // commits only in this worktree's HEAD history
)

// Branch actions.
const (
	BranchDelete = "delete"
	BranchKeep   = "keep"
)

// Blocker is one reason a worktree cannot be removed.
type Blocker struct {
	Kind    string   `json:"kind"`
	Message string   `json:"message"`
	Paths   []string `json:"paths,omitempty"`
}

// Loss is what removal would delete for good, grouped per top-level path.
type Loss struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
	Commits int    `json:"commits,omitempty"`
}

// Preview is what removing a task's worktree would block on or delete. LossHash
// identifies the exact loss list: a removal confirmed for one hash is refused when the
// worktree has changed since.
type Preview struct {
	Exists       bool      `json:"exists"`
	Path         string    `json:"path"`
	Branch       string    `json:"branch"`
	Blockers     []Blocker `json:"blockers"`
	Losses       []Loss    `json:"losses"`
	BranchAction string    `json:"branch_action"`
	BranchReason string    `json:"branch_reason,omitempty"`
	LossHash     string    `json:"loss_hash"`
}

// RemoveResult is what RemoveWorktree did.
type RemoveResult struct {
	Removed       bool
	BranchDeleted bool
	BranchReason  string // why the branch was kept
}

type worktreeEntry struct {
	path   string // resolved
	branch string // refs/heads/..., "" when detached
}

// listWorktrees parses `git worktree list --porcelain -z` of the repository.
func listWorktrees(repo string) ([]worktreeEntry, error) {
	out, err := newReader(repo).git("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w", err)
	}
	var list []worktreeEntry
	for _, field := range strings.Split(out, "\x00") {
		switch {
		case strings.HasPrefix(field, "worktree "):
			list = append(list, worktreeEntry{path: resolve(strings.TrimPrefix(field, "worktree "))})
		case strings.HasPrefix(field, "branch ") && len(list) > 0:
			list[len(list)-1].branch = strings.TrimPrefix(field, "branch ")
		}
	}
	return list, nil
}

// resolve returns p with symbolic links resolved; for a path that no longer exists, its
// parent is resolved instead (git prints real paths, a stored path may not be one).
func resolve(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(parent, filepath.Base(p))
	}
	return filepath.Clean(p)
}

func within(root, p string) bool {
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// PreviewRemoval reports, without changing anything, what removing the task worktree at
// wtPath (on branch, started at base) would block on or delete, and whether its branch
// would be deleted.
func (m *Manager) PreviewRemoval(repo, wtPath, branch, base string) (Preview, error) {
	p := Preview{Path: wtPath, Branch: branch, Blockers: []Blocker{}, Losses: []Loss{}}
	wts, err := listWorktrees(repo)
	if err != nil {
		return p, err
	}
	self := resolve(wtPath)
	fi, err := os.Lstat(wtPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return p, err
	default:
		p.Exists = true
		if b := m.checkLocation(fi, self, wts); b != "" {
			p.Blockers = append(p.Blockers, Blocker{Kind: BlockLocation, Message: b})
		}
	}
	p.BranchAction, p.BranchReason = branchAction(repo, branch, base, self, wts)
	var differing []fileStamp
	if p.Exists && len(p.Blockers) == 0 {
		if differing, err = inspectWorktree(repo, wtPath, &p); err != nil {
			return p, err
		}
	}
	p.LossHash = lossHash(p.Losses, differing)
	return p, nil
}

// checkLocation refuses anything but a registered worktree directory inside the worktree
// folder: the path is the database's word, and removal must never reach the main checkout
// or follow a link.
func (m *Manager) checkLocation(fi fs.FileInfo, self string, wts []worktreeEntry) string {
	if fi.Mode()&fs.ModeSymlink != 0 {
		return "the worktree folder is a symbolic link"
	}
	if !fi.IsDir() {
		return "the worktree path is not a folder"
	}
	if !within(resolve(m.worktreeRoot), self) {
		return "the worktree is outside the worktree folder " + m.worktreeRoot
	}
	for _, w := range wts {
		if w.path == self {
			return ""
		}
	}
	return "the folder is not a registered worktree of the repository"
}

// branchAction deletes the task branch only when it holds nothing: its tip and every
// entry of its history are the commit the task started at, and no other worktree has it
// checked out. Without a recorded start the branch is kept.
func branchAction(repo, branch, base, self string, wts []worktreeEntry) (string, string) {
	if branch == "" {
		return BranchKeep, "the task has no branch"
	}
	if base == "" {
		return BranchKeep, "the task's starting commit is unknown"
	}
	ref := "refs/heads/" + branch
	r := newReader(repo)
	tip, err := r.git("rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return BranchKeep, "the branch no longer exists"
	}
	if strings.TrimSpace(tip) != base {
		return BranchKeep, "the branch has commits"
	}
	hist, err := r.git("reflog", "show", "--format=%H", ref, "--")
	if err != nil {
		return BranchKeep, "the branch history could not be read"
	}
	for _, h := range strings.Fields(hist) {
		if h != base {
			return BranchKeep, "the branch history has other commits"
		}
	}
	for _, w := range wts {
		if w.branch == ref && w.path != self {
			return BranchKeep, "the branch is checked out at " + w.path
		}
	}
	return BranchDelete, ""
}

// inspectWorktree adds the blockers and losses found inside a registered worktree and
// returns the differing ignored files (for the hash).
func inspectWorktree(repo, wt string, p *Preview) ([]fileStamp, error) {
	r := newReader(wt)
	status, err := r.git("status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	if paths := statusPaths(status); len(paths) > 0 {
		b := Blocker{Kind: BlockUncommitted, Message: fmt.Sprintf("%d modified or untracked files: commit or delete them first", len(paths))}
		if len(paths) > maxListedPaths {
			paths = append(paths[:maxListedPaths:maxListedPaths], fmt.Sprintf("… %d more", len(paths)-maxListedPaths))
		}
		b.Paths = paths
		p.Blockers = append(p.Blockers, b)
	}
	// exit 1: HEAD is detached.
	if _, err := r.git("symbolic-ref", "-q", "HEAD"); exitCode(err) == 1 {
		n, err := countOnly(r, "HEAD")
		if err != nil {
			return nil, err
		}
		if n > 0 {
			p.Blockers = append(p.Blockers, Blocker{Kind: BlockDetached,
				Message: fmt.Sprintf("%d commits are only on a detached HEAD: put them on a branch first", n)})
		}
	} else if err != nil {
		return nil, fmt.Errorf("git symbolic-ref: %w", err)
	}
	// A commit that was reset away lives on only in this worktree's HEAD history, which
	// goes with the worktree. (--not --all would count every worktree's HEAD as reachable.)
	// Fails closed: a history that cannot be read may hold commits (no reflog: empty output).
	hist, err := r.git("reflog", "show", "--format=%H", "-n", "10000", "HEAD", "--")
	if err != nil {
		return nil, fmt.Errorf("git reflog: %w", err)
	}
	if hashes := uniq(strings.Fields(hist)); len(hashes) > 0 {
		n, err := countOnly(r, hashes...)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			p.Losses = append(p.Losses, Loss{Path: "HEAD", Kind: LossReflog, Commits: n})
		}
	}
	ignored, err := r.git("ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	return compareIgnored(repo, wt, ignored, p)
}

// countOnly counts the commits reachable from revs but from no branch, tag or remote.
func countOnly(r *reader, revs ...string) (int, error) {
	args := append([]string{"rev-list", "--count", "--ignore-missing"}, revs...)
	out, err := r.git(append(args, "--not", "--branches", "--tags", "--remotes", "--")...)
	if err != nil {
		return 0, fmt.Errorf("git rev-list: %w", err)
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// statusPaths lists the paths of `git status --porcelain=v1 -z` records.
func statusPaths(out string) []string {
	tok := strings.Split(out, "\x00")
	var paths []string
	for i := 0; i < len(tok); i++ {
		rec := tok[i]
		if len(rec) < 4 {
			continue
		}
		paths = append(paths, rec[3:])
		if rec[0] == 'R' || rec[0] == 'C' || rec[1] == 'R' || rec[1] == 'C' {
			i++ // the original path follows as its own field
		}
	}
	return paths
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// fileStamp identifies one differing file in the loss hash.
type fileStamp struct {
	rel   string
	size  int64
	mtime int64
}

// compareIgnored groups the ignored entries per top-level path and records as losses the
// files that differ from the same path in the main checkout. Identical copies (the
// .worktreeinclude files) are disposable. Walks never follow links.
func compareIgnored(repo, wt, listing string, p *Preview) ([]fileStamp, error) {
	groups := map[string][]string{}
	for _, e := range strings.Split(listing, "\x00") {
		if e == "" {
			continue
		}
		top, _, _ := strings.Cut(strings.TrimSuffix(e, "/"), "/")
		groups[top] = append(groups[top], strings.TrimSuffix(e, "/"))
	}
	if len(groups) == 0 {
		return nil, nil
	}
	tops := make([]string, 0, len(groups))
	for t := range groups {
		tops = append(tops, t)
	}
	sort.Strings(tops)
	wroot, err := os.OpenRoot(wt)
	if err != nil {
		return nil, err
	}
	defer wroot.Close()
	mroot, err := os.OpenRoot(repo)
	if err != nil {
		return nil, err
	}
	defer mroot.Close()

	budget, byteBudget := maxPreviewFiles, maxPreviewBytes
	var differing []fileStamp
	for _, top := range tops {
		label := top
		if fi, err := wroot.Lstat(top); err == nil && fi.IsDir() {
			label += "/"
		}
		loss := Loss{Path: label, Kind: LossIgnored}
		over := false
		var nested []string
		for _, entry := range groups[top] {
			// WalkDir would follow a link given as its start: a link is compared, not walked.
			if fi, err := wroot.Lstat(entry); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				if same, _ := sameInMain(wroot, mroot, entry, fi); !same {
					loss.Files++
					differing = append(differing, fileStamp{entry, fi.Size(), fi.ModTime().UnixNano()})
				}
				continue
			}
			err := fs.WalkDir(wroot.FS(), entry, func(rel string, d fs.DirEntry, err error) error {
				if err != nil { // unreadable: cannot be shown to match the main checkout
					loss.Files++
					differing = append(differing, fileStamp{rel: rel})
					if d != nil && d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				if d.IsDir() {
					if _, err := wroot.Lstat(path.Join(rel, ".git")); err == nil {
						nested = append(nested, rel)
						return fs.SkipDir
					}
					return nil
				}
				info, err := d.Info()
				if err != nil {
					loss.Files++
					differing = append(differing, fileStamp{rel: rel})
					return nil
				}
				if budget == 0 || byteBudget < info.Size() {
					over = true
					return fs.SkipAll
				}
				budget--
				byteBudget -= info.Size()
				if same, err := sameInMain(wroot, mroot, rel, info); err != nil || !same {
					loss.Files++
					loss.Bytes += info.Size()
					differing = append(differing, fileStamp{rel, info.Size(), info.ModTime().UnixNano()})
				}
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("reading %s: %w", entry, err)
			}
			if over {
				break
			}
		}
		for _, n := range nested {
			p.Losses = append(p.Losses, Loss{Path: n + "/", Kind: LossNested})
		}
		if over {
			loss.Kind = LossTooLarge
		}
		if loss.Files > 0 || over {
			p.Losses = append(p.Losses, loss)
		}
	}
	return differing, nil
}

// sameInMain reports whether the worktree file rel has an identical copy at the same path
// in the main checkout (a link: the same target).
func sameInMain(wroot, mroot *os.Root, rel string, info fs.FileInfo) (bool, error) {
	mi, err := mroot.Lstat(rel)
	if err != nil {
		return false, nil
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		if mi.Mode()&fs.ModeSymlink == 0 {
			return false, nil
		}
		a, err1 := wroot.Readlink(rel)
		b, err2 := mroot.Readlink(rel)
		return err1 == nil && err2 == nil && a == b, nil
	case !info.Mode().IsRegular() || !mi.Mode().IsRegular() || info.Size() != mi.Size():
		return false, nil
	}
	a, err := openRegular(wroot, rel)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := openRegular(mroot, rel)
	if err != nil {
		return false, nil
	}
	defer b.Close()
	return sameContent(a, b)
}

func openRegular(root *os.Root, rel string) (*os.File, error) {
	fh, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() {
		fh.Close()
		return nil, errors.New("not a regular file")
	}
	return fh, nil
}

func sameContent(a, b io.Reader) (bool, error) {
	ba, bb := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, ea := io.ReadFull(a, ba)
		nb, eb := io.ReadFull(b, bb)
		if na != nb || !bytes.Equal(ba[:na], bb[:nb]) {
			return false, nil
		}
		aDone := ea == io.EOF || ea == io.ErrUnexpectedEOF
		bDone := eb == io.EOF || eb == io.ErrUnexpectedEOF
		switch {
		case aDone && bDone:
			return true, nil
		case aDone != bDone:
			return false, nil
		case ea != nil:
			return false, ea
		case eb != nil:
			return false, eb
		}
	}
}

// lossHash identifies a loss list and the exact files behind it. Blockers are not part of
// it: removal re-checks them anyway.
func lossHash(losses []Loss, differing []fileStamp) string {
	ls := append([]Loss(nil), losses...)
	sort.Slice(ls, func(i, j int) bool {
		if ls[i].Path != ls[j].Path {
			return ls[i].Path < ls[j].Path
		}
		return ls[i].Kind < ls[j].Kind
	})
	stamps := append([]fileStamp(nil), differing...)
	sort.Slice(stamps, func(i, j int) bool { return stamps[i].rel < stamps[j].rel })
	h := sha256.New()
	for _, l := range ls {
		fmt.Fprintf(h, "loss\x00%s\x00%s\x00%d\x00%d\x00%d\n", l.Path, l.Kind, l.Files, l.Bytes, l.Commits)
	}
	for _, f := range stamps {
		fmt.Fprintf(h, "file\x00%s\x00%d\x00%d\n", f.rel, f.size, f.mtime)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// RemoveWorktree removes the task worktree when a fresh preview has no blockers and its
// loss hash equals confirmedHash (the hash of the preview the decision was made on; empty:
// NoLossHash), then
// deletes the branch when it holds nothing. It never forces: git itself refuses modified
// or untracked files. A missing folder is only pruned from git's list. The fresh preview
// is returned with ErrRemovalBlocked or ErrPreviewChanged.
func (m *Manager) RemoveWorktree(repo, wtPath, branch, base, confirmedHash string) (RemoveResult, Preview, error) {
	var res RemoveResult
	p, err := m.PreviewRemoval(repo, wtPath, branch, base)
	if err != nil {
		return res, p, err
	}
	if len(p.Blockers) > 0 {
		return res, p, ErrRemovalBlocked
	}
	if confirmedHash == "" {
		confirmedHash = NoLossHash
	}
	if p.LossHash != confirmedHash {
		return res, p, ErrPreviewChanged
	}
	mut := newMutator(repo)
	if p.Exists {
		if _, err := mut.git("worktree", "remove", wtPath); err != nil {
			return res, p, fmt.Errorf("git worktree remove: %w", err)
		}
	} else if _, err := mut.git("worktree", "prune"); err != nil {
		return res, p, fmt.Errorf("git worktree prune: %w", err)
	}
	res.Removed = true
	res.BranchReason = p.BranchReason
	if p.BranchAction == BranchDelete {
		if _, err := mut.git("update-ref", "-d", "refs/heads/"+branch, base); err != nil {
			res.BranchReason = "the branch could not be deleted: " + err.Error()
		} else {
			res.BranchDeleted = true
		}
	}
	return res, p, nil
}

// RestoreWorktree recreates a removed task worktree at the same path: from its branch, or,
// when the branch was deleted, as a new branch of the same name at the task's starting
// commit.
func (m *Manager) RestoreWorktree(repo, wtPath, branch, base string) error {
	if !within(resolve(m.worktreeRoot), resolve(wtPath)) {
		return fmt.Errorf("worktree path %s is outside the worktree folder", wtPath)
	}
	if branch == "" {
		return errors.New("the task has no branch to recreate its worktree from")
	}
	if err := os.MkdirAll(m.worktreeRoot, 0o700); err != nil {
		return err
	}
	mut := newMutator(repo)
	if _, err := mut.git("worktree", "prune"); err != nil {
		return fmt.Errorf("git worktree prune: %w", err)
	}
	ref := "refs/heads/" + branch
	if _, err := mut.git("rev-parse", "--verify", "--quiet", ref); err == nil {
		wts, err := listWorktrees(repo)
		if err != nil {
			return err
		}
		for _, w := range wts {
			if w.branch == ref {
				return fmt.Errorf("branch %s is checked out at %s", branch, w.path)
			}
		}
		if _, err := mut.git("worktree", "add", wtPath, branch); err != nil {
			return fmt.Errorf("git worktree add: %w", err)
		}
		return nil
	}
	if base == "" || !ObjectExists(repo, base+"^{commit}") {
		return fmt.Errorf("branch %s and the task's starting commit are both gone", branch)
	}
	if _, err := mut.git("worktree", "add", "-b", branch, wtPath, base); err != nil {
		return fmt.Errorf("git worktree add: %w", err)
	}
	return nil
}
