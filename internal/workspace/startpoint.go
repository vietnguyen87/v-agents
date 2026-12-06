package workspace

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// MaxRefLength bounds a start point the user types ("Branch from").
	MaxRefLength = 200
	// fetchTimeout bounds the fetch that refreshes a task's start point, so task launch
	// never waits on an unreachable remote (no VPN) for longer than this.
	fetchTimeout = 30 * time.Second
	// sshFetchCommand makes ssh fail instead of prompting (no terminal under launchd) and
	// gives up quickly when the host does not answer. It replaces any core.sshCommand,
	// which the agent could have written into the repository's config.
	sshFetchCommand = "ssh -o BatchMode=yes -o ConnectTimeout=10"
)

// CheckRef refuses start points git could read as an option or that are not a plain
// revision: empty, too long, starting with '-', or containing spaces or control characters.
func CheckRef(ref string) error {
	switch {
	case ref == "":
		return errors.New("start point is empty")
	case len(ref) > MaxRefLength:
		return fmt.Errorf("start point is longer than %d characters", MaxRefLength)
	case strings.HasPrefix(ref, "-"):
		return fmt.Errorf("start point %q may not start with '-'", ref)
	case strings.IndexFunc(ref, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return fmt.Errorf("start point %q may not contain spaces or control characters", ref)
	}
	return nil
}

// StartRef reads a start point: for a remote-tracking ref ("origin/master",
// "remotes/origin/master" or "refs/remotes/origin/master" for a configured remote) it
// returns the remote and branch to fetch, and resolve is the ref's full name, so a local
// branch that happens to be called "origin/master" cannot stand in for it. For anything
// else (a local branch, a tag, a commit) remote is "" and resolve is ref itself. The ref
// need not exist yet: the fetch creates a remote-tracking ref.
func StartRef(repo, ref string) (resolve, remote, branch string, err error) {
	if err := CheckRef(ref); err != nil {
		return "", "", "", err
	}
	name := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/"), "remotes/")
	out, err := newReader(repo).git("remote")
	if err != nil {
		return ref, "", "", nil
	}
	// Remote names may contain '/': the longest matching remote wins.
	for _, r := range strings.Fields(out) {
		if b, found := strings.CutPrefix(name, r+"/"); found && b != "" && len(r) > len(remote) {
			remote, branch = r, b
		}
	}
	switch {
	case remote == "":
		return ref, "", "", nil
	case branch == "HEAD":
		// origin/HEAD follows whatever the remote's default branch was at clone time, which
		// can be long stale; fetching "HEAD" would not update it either.
		return "", "", "", fmt.Errorf("%s/HEAD may point to a stale branch: name the branch instead (e.g. %s/master)", remote, remote)
	}
	// The branch goes into a fetch refspec: it must be a valid branch name.
	if _, err := newReader(repo).git("check-ref-format", "refs/heads/"+branch); err != nil {
		return "", "", "", fmt.Errorf("%q is not a valid branch name on %s", branch, remote)
	}
	return "refs/remotes/" + remote + "/" + branch, remote, branch, nil
}

// fetchConfig blanks the credential helper and askpass program a repository may configure,
// so a fetch that needs a password fails (and falls back to the local ref) instead of
// running them.
var fetchConfig = []string{"-c", "credential.helper=", "-c", "core.askPass="}

// fetchProtocols limits the fetch to ssh, https and local transports. As an environment
// variable it overrides every protocol.* setting, including a repository's own
// protocol.<name>.allow, so git://+core.gitProxy, ext:: and other remote helpers cannot run.
const fetchProtocols = "GIT_ALLOW_PROTOCOL=ssh:https:file"

// FetchRef updates refs/remotes/<remote>/<branch> from the remote without prompting and
// without running anything the repository configures: no terminal prompt, ssh in batch
// mode with a short connect timeout (core.sshCommand ignored), the stock upload-pack,
// fetchProtocols' transports, no credential helper or askpass (fetchConfig), no hooks,
// submodules or auto maintenance,
// at most fetchTimeout overall. The explicit refspec updates the ref even when the
// remote's configured refspec does not cover the branch. The error carries git's own
// message (redact before showing).
func FetchRef(repo, remote, branch string) error {
	r := newMutator(repo)
	r.timeout = fetchTimeout
	r.pre = append(r.pre, fetchConfig...)
	r.env = []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", fetchProtocols, "GIT_SSH_COMMAND=" + sshFetchCommand}
	refspec := "+refs/heads/" + branch + ":refs/remotes/" + remote + "/" + branch
	if _, err := r.git("fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--no-auto-maintenance",
		"--upload-pack=git-upload-pack", "--end-of-options", remote, refspec); err != nil {
		if msg := strings.TrimSpace(err.Error()); msg != "" {
			return errors.New(firstLines(msg, 3))
		}
		return err
	}
	return nil
}

// ResolveStart returns the commit that ref points to in repo.
func ResolveStart(repo, ref string) (string, error) {
	if err := CheckRef(ref); err != nil {
		return "", err
	}
	out, err := newReader(repo).git("rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%q is not a branch, remote branch or commit in this repository", strings.TrimPrefix(ref, "refs/remotes/"))
	}
	return strings.TrimSpace(out), nil
}

// RefUpdated says when ref last moved in repo: the time of its newest reflog entry (for a
// remote-tracking ref, the last fetch that changed it), else its commit's date. "" when
// neither is known.
func RefUpdated(repo, ref string) string {
	r := newReader(repo)
	if full, err := r.git("rev-parse", "--verify", "--quiet", "--symbolic-full-name", "--end-of-options", ref); err == nil {
		if full = strings.TrimSpace(full); full != "" {
			// %gd prints the selector, e.g. refs/remotes/origin/master@{1764900000} with --date=unix.
			if out, err := r.git("log", "-g", "-1", "--date=unix", "--format=%gd", "--end-of-options", full); err == nil {
				sel := strings.TrimSpace(out)
				if i := strings.LastIndex(sel, "@{"); i >= 0 && strings.HasSuffix(sel, "}") {
					if sec, err := strconv.ParseInt(sel[i+2:len(sel)-1], 10, 64); err == nil {
						return "last updated " + time.Unix(sec, 0).Format("2006-01-02 15:04")
					}
				}
			}
		}
	}
	if out, err := r.git("log", "-1", "--format=%cI", "--end-of-options", ref+"^{commit}"); err == nil {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(out)); err == nil {
			return "commit dated " + t.Local().Format("2006-01-02 15:04")
		}
	}
	return ""
}

// firstLines keeps the first n non-empty lines of git's message: the cause (ssh's own
// line, git's fatal) comes first, generic advice after it.
func firstLines(s string, n int) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			keep = append(keep, l)
		}
	}
	if len(keep) > n {
		keep = keep[:n]
	}
	return strings.Join(keep, "\n")
}
