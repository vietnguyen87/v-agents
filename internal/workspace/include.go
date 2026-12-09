package workspace

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
)

// IncludeFile lists, one literal path per line, the repository's gitignored local files a
// new worktree should get a copy of (project instructions, local config, .env files).
const IncludeFile = ".worktreeinclude"

// Limits for copying included files. Over the cap nothing is copied; they are variables so
// tests can lower them.
var (
	maxIncludeFiles       = 1000
	maxIncludeBytes int64 = 100 << 20
)

// maxIncludeListBytes bounds the include file itself.
const maxIncludeListBytes = 64 << 10

// SkipMissing is the reason for a listed path that does not exist in the main checkout;
// like Orca, it is not worth a warning (a repo may list files only some checkouts have).
const SkipMissing = "missing"

// Skip is one listed path (or a file under it) that was not copied.
type Skip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// IncludeResult reports what CopyIncluded did.
type IncludeResult struct {
	Copied      int
	Bytes       int64
	Skipped     []Skip
	Unsupported []string // lines that are not literal paths (globs, negations, "..", absolute)
	CapHit      bool     // more than maxIncludeFiles files or maxIncludeBytes: nothing copied
}

// Lines renders the warning as "path — reason" lines (missing paths left out).
func (r IncludeResult) Lines() []string {
	var out []string
	if r.CapHit {
		out = append(out, fmt.Sprintf("%s — more than %d files or %d MB listed; nothing was copied", IncludeFile, maxIncludeFiles, maxIncludeBytes>>20))
	}
	for _, l := range r.Unsupported {
		out = append(out, l+" — not a literal path (globs, \"!\", \"..\" and absolute paths are not supported)")
	}
	for _, s := range r.Skipped {
		if s.Reason != SkipMissing {
			out = append(out, s.Path+" — "+s.Reason)
		}
	}
	return out
}

type includeFile struct {
	rel  string
	size int64
}

// CopyIncluded copies into the new worktree at worktreePath each path listed in the main
// checkout's .worktreeinclude that exists there and is gitignored: a file, or every regular
// file under a directory. Symbolic links are never followed or copied, nested repositories
// and tracked or non-ignored paths are skipped, files already in the worktree are never
// overwritten, and file modes are kept. Every read goes through os.Root, so a path swapped
// for a link cannot reach outside either checkout. No include file: an empty result.
// Per-file problems are reported in the result; the error is for an unreadable list or
// checkout.
func (m *Manager) CopyIncluded(repoPath, worktreePath string) (IncludeResult, error) {
	var res IncludeResult
	src, err := os.OpenRoot(repoPath)
	if err != nil {
		return res, err
	}
	defer src.Close()
	lines, err := readIncludeList(src)
	if err != nil || len(lines) == 0 {
		return res, err
	}
	type candidate struct {
		rel string
		fi  fs.FileInfo
	}
	var cands []candidate
	for _, line := range lines {
		rel, ok := literalPath(line)
		if !ok {
			res.Unsupported = append(res.Unsupported, line)
			continue
		}
		fi, err := src.Lstat(rel)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			res.Skipped = append(res.Skipped, Skip{rel, SkipMissing})
		case err != nil:
			res.Skipped = append(res.Skipped, Skip{rel, "unreadable: " + errText(err)})
		case fi.Mode()&fs.ModeSymlink != 0:
			res.Skipped = append(res.Skipped, Skip{rel, "symbolic link"})
		case !fi.IsDir() && !fi.Mode().IsRegular():
			res.Skipped = append(res.Skipped, Skip{rel, "not a regular file or directory"})
		default:
			cands = append(cands, candidate{rel, fi})
		}
	}
	rels := make([]string, len(cands))
	for i, c := range cands {
		rels[i] = c.rel
	}
	ignored, ierr := m.ignoredPaths(repoPath, rels)
	var files []includeFile
	seen := map[string]bool{}
	var total int64
	over := func() bool { return len(files) > maxIncludeFiles || total > maxIncludeBytes }
	add := func(rel string, size int64) {
		if !seen[rel] {
			seen[rel] = true
			files = append(files, includeFile{rel, size})
			total += size
		}
	}
	for _, c := range cands {
		rel, fi := c.rel, c.fi
		switch {
		case ierr != nil:
			res.Skipped = append(res.Skipped, Skip{rel, "could not check ignore rules: " + errText(ierr)})
			continue
		case !ignored[rel]: // tracked files are never reported as ignored
			res.Skipped = append(res.Skipped, Skip{rel, "not gitignored"})
			continue
		case !fi.IsDir():
			add(rel, fi.Size())
			continue
		}
		werr := fs.WalkDir(src.FS(), rel, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				res.Skipped = append(res.Skipped, Skip{p, "unreadable: " + errText(err)})
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if _, err := src.Lstat(path.Join(p, ".git")); err == nil {
					res.Skipped = append(res.Skipped, Skip{p, "nested repository"})
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() { // symbolic links, sockets, FIFOs: never followed or copied
				return nil
			}
			info, err := d.Info()
			if err != nil {
				res.Skipped = append(res.Skipped, Skip{p, "unreadable: " + errText(err)})
				return nil
			}
			add(p, info.Size())
			if over() { // nothing is copied anyway
				return fs.SkipAll
			}
			return nil
		})
		if werr != nil {
			res.Skipped = append(res.Skipped, Skip{rel, "unreadable: " + errText(werr)})
		}
		if over() {
			break
		}
	}
	// The cap covers listed files and directory contents alike: over it, nothing is copied.
	if over() {
		res.CapHit = true
		return res, nil
	}
	if len(files) == 0 {
		return res, nil
	}
	dst, err := os.OpenRoot(worktreePath)
	if err != nil {
		return res, err
	}
	defer dst.Close()
	for _, f := range files {
		n, reason := copyOne(src, dst, f)
		if reason != "" {
			res.Skipped = append(res.Skipped, Skip{f.rel, reason})
			continue
		}
		res.Copied++
		res.Bytes += n
	}
	return res, nil
}

// ignoredPaths asks git, in one call, which of the paths are gitignored. Each one is
// passed as "./path" so git reads it literally (a leading ":" would be pathspec magic);
// git prints the ignored ones as given (exit 1: none is). A path git prints quoted is
// taken as not ignored.
func (m *Manager) ignoredPaths(repo string, rels []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(rels) == 0 {
		return out, nil
	}
	args := []string{"check-ignore", "--"}
	for _, rel := range rels {
		args = append(args, "./"+rel)
	}
	r := m.reader(repo).patterned().withConfig("core.quotePath=false")
	listed, err := r.git(args...)
	if exitCode(err) == 1 {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, l := range strings.Split(listed, "\n") {
		if p, ok := strings.CutPrefix(l, "./"); ok {
			out[p] = true
		}
	}
	return out, nil
}

// readIncludeList reads the include file's non-empty, non-comment lines. A missing file
// is an empty list.
func readIncludeList(root *os.Root) ([]string, error) {
	fh, err := root.OpenFile(IncludeFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %s", IncludeFile, errText(err))
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", IncludeFile)
	}
	if st.Size() > maxIncludeListBytes {
		return nil, fmt.Errorf("%s is larger than %d KB", IncludeFile, maxIncludeListBytes>>10)
	}
	body, err := io.ReadAll(io.LimitReader(fh, maxIncludeListBytes))
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(string(body), "\n") {
		l = strings.TrimSpace(l)
		if l != "" && !strings.HasPrefix(l, "#") {
			lines = append(lines, l)
		}
	}
	return lines, nil
}

// literalPath turns one include line into a clean relative path, or reports false for
// what is not a literal path inside the checkout: patterns, negations, absolute paths,
// ".." components and git's own directory.
func literalPath(line string) (string, bool) {
	if strings.ContainsAny(line, "*?[\\") || strings.HasPrefix(line, "!") {
		return "", false
	}
	line = strings.TrimSuffix(line, "/")
	if !filepath.IsLocal(line) {
		return "", false
	}
	for _, part := range strings.Split(line, "/") {
		if part == ".." {
			return "", false
		}
	}
	rel := path.Clean(line)
	if rel == "." {
		return "", false
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, ".git") { // a repository's own files (any case: macOS disks fold it)
			return "", false
		}
	}
	return rel, true
}

// copyOne copies one regular file from the main checkout into the worktree, keeping its
// mode. It returns the bytes copied, or the reason it was skipped. A partial copy is
// removed.
func copyOne(src, dst *os.Root, f includeFile) (int64, string) {
	if _, err := dst.Lstat(f.rel); err == nil {
		return 0, "already in worktree"
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, "destination unreadable: " + errText(err)
	}
	// The file may have changed since it was listed: refuse a link and never block on a FIFO.
	in, err := src.OpenFile(f.rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, "unreadable: " + errText(err)
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return 0, "not a regular file"
	}
	if st.Size() != f.size {
		return 0, "changed while copying"
	}
	if dir := path.Dir(f.rel); dir != "." {
		if err := dst.MkdirAll(dir, 0o755); err != nil {
			return 0, "could not create folder: " + errText(err)
		}
	}
	perm := st.Mode().Perm()
	out, err := dst.OpenFile(f.rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return 0, "could not create: " + errText(err)
	}
	n, err := io.CopyN(out, in, f.size)
	if err == nil {
		err = out.Chmod(perm) // exact mode, whatever the umask
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = dst.Remove(f.rel)
		return 0, "copy failed: " + errText(err)
	}
	return n, ""
}

// errText is an error without the path prefix *PathError adds (paths are reported separately).
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}
