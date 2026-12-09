package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Fingerprint limits: past maxFingerprintPaths changed (or untracked) paths the state is
// unknown; a file over maxFingerprintFile bytes counts by size and mtime only.
const (
	maxFingerprintPaths = 2000
	maxFingerprintFile  = 1 << 20
)

// HeadOrEmptyTree returns the commit checked out in dir, or the empty tree when the
// repository has no commits yet.
func (m *Manager) HeadOrEmptyTree(dir string) string {
	if head, err := m.HeadCommit(dir); err == nil {
		return head
	}
	return m.EmptyTree(dir)
}

// Fingerprint hashes the work tree at dir relative to head: every path that differs from
// head (tracked, staged or not) plus every untracked, non-ignored file, each with its
// current content and mode in the work tree. Staging, committing or un-tracking the same
// content leaves it unchanged as long as the same head is passed. It returns an error
// (state unknown) when ctx ends first or there are too many paths.
//
// It runs no repository-configured program (no textconv, external diff or filter),
// follows no symbolic link and never blocks on a FIFO.
func (m *Manager) Fingerprint(ctx context.Context, dir, head string) (string, error) {
	if head == "" {
		return "", errors.New("no head to fingerprint against")
	}
	r := m.reader(dir)
	bound := func() error {
		if dl, ok := ctx.Deadline(); ok {
			left := time.Until(dl)
			if left <= 0 {
				return fmt.Errorf("fingerprint: %w", context.DeadlineExceeded)
			}
			r = r.withTimeout(left)
		}
		if ctx.Err() != nil {
			return fmt.Errorf("fingerprint: %w", context.DeadlineExceeded)
		}
		return nil
	}
	if err := bound(); err != nil {
		return "", err
	}
	out, err := r.git("diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", head, "--")
	if err != nil {
		return "", fmt.Errorf("git diff: %w", err)
	}
	if err := bound(); err != nil {
		return "", err
	}
	others, err := r.untracked()
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	for _, p := range append(strings.Split(out, "\x00"), others...) {
		if p != "" {
			seen[p] = true
		}
	}
	if len(seen) > maxFingerprintPaths {
		return "", fmt.Errorf("more than %d changed files", maxFingerprintPaths)
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	h := sha256.New()
	fmt.Fprintf(h, "head %s\x00", head)
	for _, p := range paths {
		if err := bound(); err != nil {
			return "", err
		}
		fmt.Fprintf(h, "path %s\x00", p)
		if err := hashPath(h, root, p); err != nil {
			fmt.Fprintf(h, "unreadable %s\x00", err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// hashPath writes one path's work tree state: absent, a link's target text, a special
// file's mode, a large file's size and mtime, else its mode and content.
func hashPath(w io.Writer, root *os.Root, name string) error {
	fi, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Fprint(w, "absent\x00")
		return nil
	case err != nil:
		return err
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := root.Readlink(name)
		fmt.Fprintf(w, "link %s\x00", target)
		return err
	case !fi.Mode().IsRegular():
		fmt.Fprintf(w, "mode %v\x00", fi.Mode())
		return nil
	case fi.Size() > maxFingerprintFile:
		fmt.Fprintf(w, "large %v %d %d\x00", fi.Mode(), fi.Size(), fi.ModTime().UnixNano())
		return nil
	}
	// The path may change between Lstat and open: refuse a link and never block on a FIFO.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		fmt.Fprint(w, "changed type\x00")
		return err
	}
	fmt.Fprintf(w, "file %v\x00", fi.Mode())
	_, err = io.Copy(w, io.LimitReader(f, maxFingerprintFile+1))
	fmt.Fprint(w, "\x00")
	return err
}
