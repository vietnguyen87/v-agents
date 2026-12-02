package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"personal-ai-workspace/internal/security"
)

// Limits for a task diff, sized for a phone on mobile data.
const (
	MaxDiffFiles  = 500
	MaxPatchBytes = 256 << 10
	// gitTimeout bounds one git call; maxGitOutput bounds what one call may return.
	gitTimeout   = 20 * time.Second
	maxGitOutput = 64 << 20
	sniffBytes   = 8000
)

// sha1EmptyTree is git's empty tree in SHA-1 repositories (EmptyTree asks git for the
// repository's own hash).
const sha1EmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// ErrNotInChanges means a requested file is not one of the task's changes.
var ErrNotInChanges = errors.New("file is not among the task's changes")

// FileChange is one changed file between a base commit and the working tree.
type FileChange struct {
	Path      string `json:"path"`
	OldPath   string `json:"old_path,omitempty"`
	Status    string `json:"status"` // added, modified, deleted, renamed, copied, type_changed, untracked
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary"`
	// Truncated marks an untracked file larger than MaxPatchBytes: its line count covers
	// only that much, as does its patch.
	Truncated bool `json:"truncated,omitempty"`
}

// reader runs read-only git commands in one work tree. The repository is the agent's to
// change, so nothing it configures may run as hostd: no optional index locks, no
// filesystem monitor, pathspecs taken literally, and every configured clean/process filter
// driver blanked (wherever its attributes come from). External diff and textconv programs
// are disabled per command.
type reader struct {
	dir string
	pre []string
}

func newReader(dir string) *reader {
	r := &reader{dir: dir, pre: []string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "log.showSignature=false",
		"--no-optional-locks", "--literal-pathspecs"}}
	out, _, _ := r.run(0, "config", "--get-regexp", `^filter\..*\.(clean|process)$`) // exit 1 = none
	for _, line := range strings.Split(out, "\n") {
		key, _, _ := strings.Cut(line, " ")
		if key == "" {
			continue
		}
		// A blanked driver must not be "required", or every diff would fail instead.
		driver := key[:strings.LastIndexByte(key, '.')]
		r.pre = append(r.pre, "-c", key+"=", "-c", driver+".required=false")
	}
	return r
}

// run executes git and returns at most limit bytes of its output (0: maxGitOutput, and
// more is an error); over reports that output was dropped.
func (r *reader) run(limit int, args ...string) (out string, over bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), r.pre...), args...)...)
	// No lazy fetch of missing objects (partial clones): it would run ssh or credential
	// helpers. WaitDelay stops waiting for a child that keeps the output pipe open.
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.WaitDelay = 2 * time.Second
	w := &capWriter{max: limit}
	if limit == 0 {
		w.max = maxGitOutput
	}
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &errb
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", false, fmt.Errorf("git %s took longer than %s", args[0], gitTimeout)
	case w.over && limit == 0:
		return "", true, fmt.Errorf("git %s returned more than %d MB", args[0], maxGitOutput>>20)
	case err != nil:
		return w.buf.String(), w.over, errors.New(strings.TrimSpace(errb.String()))
	}
	return w.buf.String(), w.over, nil
}

// capWriter keeps the first max bytes and drops the rest, so git can finish.
type capWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room < len(p) {
		w.over = true
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

func (r *reader) git(args ...string) (string, error) {
	out, _, err := r.run(0, args...)
	return out, err
}

// Toplevel returns the root of the work tree that contains dir.
func Toplevel(dir string) (string, error) {
	out, err := newReader(dir).git("rev-parse", "--show-toplevel")
	return strings.TrimSpace(out), err
}

// HeadCommit returns the commit checked out in dir ("" with an error when there is none).
func HeadCommit(dir string) (string, error) {
	out, err := newReader(dir).git("rev-parse", "--verify", "HEAD^{commit}")
	return strings.TrimSpace(out), err
}

// EmptyTree returns the repository's empty tree id: the base when a task starts in a
// repository without commits.
func EmptyTree(dir string) string {
	if out, err := newReader(dir).git("hash-object", "-t", "tree", os.DevNull); err == nil {
		return strings.TrimSpace(out)
	}
	return sha1EmptyTree
}

// ObjectExists reports whether rev names a commit or tree in the repository at dir.
func ObjectExists(dir, rev string) bool {
	_, err := newReader(dir).git("rev-parse", "--verify", "--quiet", rev+"^{tree}")
	return err == nil
}

// BranchStart returns the commit a local branch was created at, from its reflog.
func BranchStart(dir, branch string) (string, error) {
	out, err := newReader(dir).git("reflog", "show", "--format=%H", "refs/heads/"+branch, "--")
	if err != nil {
		return "", err
	}
	lines := strings.Fields(out)
	if len(lines) == 0 {
		return "", fmt.Errorf("no reflog for branch %s", branch)
	}
	return lines[len(lines)-1], nil // newest first: the last entry is the creation
}

var statusNames = map[byte]string{'A': "added", 'M': "modified", 'D': "deleted", 'R': "renamed", 'C': "copied", 'T': "type_changed"}

// tracked lists tracked files that differ between base and the work tree, committed or not.
func (r *reader) tracked(base string) (map[string]*FileChange, error) {
	byPath := map[string]*FileChange{}
	ns, err := r.git("diff", "--name-status", "-z", "-M", "--no-ext-diff", "--no-textconv", base, "--")
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}
	tok := strings.Split(ns, "\x00")
	for i := 0; i+1 < len(tok); {
		st := tok[i]
		if st == "" {
			break
		}
		f := FileChange{Status: statusNames[st[0]]}
		if f.Status == "" {
			f.Status = "modified"
		}
		if st[0] == 'R' || st[0] == 'C' {
			if i+2 >= len(tok) {
				break
			}
			f.OldPath, f.Path = tok[i+1], tok[i+2]
			i += 3
		} else {
			f.Path = tok[i+1]
			i += 2
		}
		byPath[f.Path] = &f
	}
	return byPath, nil
}

// counts fills line counts and the binary flag of tracked changes.
func (r *reader) counts(base string, byPath map[string]*FileChange) error {
	num, err := r.git("diff", "--numstat", "-z", "-M", "--no-ext-diff", "--no-textconv", base, "--")
	if err != nil {
		return fmt.Errorf("git diff: %w", err)
	}
	tok := strings.Split(num, "\x00")
	for i := 0; i < len(tok); {
		parts := strings.SplitN(tok[i], "\t", 3)
		if len(parts) < 3 {
			break
		}
		path := parts[2]
		i++
		if path == "" { // rename/copy: old and new path follow as separate fields
			if i+1 >= len(tok) {
				break
			}
			path = tok[i+1]
			i += 2
		}
		if f, ok := byPath[path]; ok {
			if parts[0] == "-" {
				f.Binary = true
			} else {
				f.Additions, _ = strconv.Atoi(parts[0])
				f.Deletions, _ = strconv.Atoi(parts[1])
			}
		}
	}
	return nil
}

// untracked lists files git does not track and does not ignore (optionally one path).
func (r *reader) untracked(paths ...string) ([]string, error) {
	out, err := r.git(append([]string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, paths...)...)
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var names []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" && !strings.HasSuffix(p, "/") { // "dir/" is a nested repository
			names = append(names, p)
		}
	}
	return names, nil
}

// Changes lists what changed in the work tree at dir since base: commits made after base,
// uncommitted changes to tracked files, and untracked files that are not ignored. It is
// sorted by path and capped at MaxDiffFiles (truncated reports the cap was hit); untracked
// files are read only after the cap, at most MaxPatchBytes each.
func Changes(dir, base string) (files []FileChange, truncated bool, err error) {
	r := newReader(dir)
	byPath, err := r.tracked(base)
	if err != nil {
		return nil, false, err
	}
	if err := r.counts(base, byPath); err != nil {
		return nil, false, err
	}
	others, err := r.untracked()
	if err != nil {
		return nil, false, err
	}
	for _, p := range others {
		if _, seen := byPath[p]; !seen {
			byPath[p] = &FileChange{Path: p, Status: "untracked"}
		}
	}
	for _, f := range byPath {
		files = append(files, *f)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	if len(files) > MaxDiffFiles {
		files, truncated = files[:MaxDiffFiles], true
	}
	for i := range files {
		if f := &files[i]; f.Status == "untracked" {
			if body, size, binary, err := readUntracked(dir, f.Path, MaxPatchBytes); err == nil {
				f.Binary, f.Truncated = binary, size > MaxPatchBytes
				if !binary {
					f.Additions = countLines(body)
				}
			}
		}
	}
	return files, truncated, nil
}

// FindChange returns the change for one path (as listed by Changes), without listing or
// reading the other files; ErrNotInChanges when the path did not change.
func FindChange(dir, base, path string) (FileChange, error) {
	if !filepath.IsLocal(path) { // absolute, "..", empty: never a change inside the work tree
		return FileChange{}, ErrNotInChanges
	}
	r := newReader(dir)
	byPath, err := r.tracked(base)
	if err != nil {
		return FileChange{}, err
	}
	if f, ok := byPath[path]; ok {
		return *f, nil
	}
	names, err := r.untracked(path)
	if err != nil {
		return FileChange{}, err
	}
	for _, n := range names {
		if n == path {
			return FileChange{Path: path, Status: "untracked"}, nil
		}
	}
	return FileChange{}, ErrNotInChanges
}

// FilePatch returns the unified diff of one change. Known secret shapes are redacted
// before the text is cut at MaxPatchBytes, so a secret is never split by the cut. Binary
// files have no patch.
func FilePatch(dir, base string, f FileChange) (patch string, binary, truncated bool, err error) {
	read := 2 * MaxPatchBytes // headroom so redaction sees whole secrets around the cut
	if f.Status == "untracked" {
		body, size, bin, err := readUntracked(dir, f.Path, read)
		if err != nil || bin {
			return "", bin, false, err
		}
		patch, truncated = untrackedPatch(f.Path, body, size <= int64(read)), size > int64(read)
	} else {
		paths := []string{f.Path}
		if f.OldPath != "" {
			paths = append(paths, f.OldPath)
		}
		args := append([]string{"diff", "-M", "--no-color", "--no-ext-diff", "--no-textconv", base, "--"}, paths...)
		var over bool
		if patch, over, err = newReader(dir).run(read, args...); err != nil {
			return "", false, false, fmt.Errorf("git diff: %w", err)
		}
		truncated = over
		if isBinaryPatch(patch) {
			return "", true, false, nil
		}
	}
	patch = security.Redact(patch)
	if len(patch) > MaxPatchBytes {
		patch, truncated = patch[:MaxPatchBytes], true
	}
	if truncated {
		if i := strings.LastIndexByte(patch, '\n'); i > 0 {
			patch = patch[:i+1] // whole lines only, which also keeps UTF-8 intact
		}
	}
	return patch, false, truncated, nil
}

func isBinaryPatch(patch string) bool {
	for _, l := range strings.Split(patch, "\n") {
		if strings.HasPrefix(l, "Binary files ") || l == "GIT binary patch" {
			return true
		}
		if strings.HasPrefix(l, "@@") {
			return false
		}
	}
	return false
}

// readUntracked reads up to limit bytes of an untracked file inside dir and returns its
// full size. Access goes through os.Root, so a path swapped for a link to outside the work
// tree cannot be read; a symbolic link itself is shown as its target text, as git records it.
func readUntracked(dir, rel string, limit int) (body []byte, size int64, binary bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, false, err
	}
	defer root.Close()
	fi, err := root.Lstat(rel)
	if err != nil {
		return nil, 0, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(rel) // reads the link, never follows it
		return []byte(target + "\n"), int64(len(target) + 1), false, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fi.Size(), true, nil
	}
	// The path may change between Lstat and open: refuse a link and never block on a FIFO.
	fh, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, false, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, 0, true, err
	}
	size = st.Size()
	body, err = io.ReadAll(io.LimitReader(fh, int64(limit)))
	if err != nil {
		return nil, 0, false, err
	}
	sniff := body
	if len(sniff) > sniffBytes {
		sniff = sniff[:sniffBytes]
	}
	return body, size, bytes.IndexByte(sniff, 0) >= 0, nil
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

// untrackedPatch renders a new file as a unified diff against /dev/null. complete is false
// when body is only the start of the file.
func untrackedPatch(path string, body []byte, complete bool) string {
	text := string(body)
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file (untracked)\n--- /dev/null\n+++ b/%s\n", path, path, path)
	if len(lines) == 0 {
		return b.String()
	}
	fmt.Fprintf(&b, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, l := range lines {
		b.WriteString("+" + l)
	}
	if complete && !strings.HasSuffix(text, "\n") {
		b.WriteString("\n\\ No newline at end of file\n")
	}
	return b.String()
}
