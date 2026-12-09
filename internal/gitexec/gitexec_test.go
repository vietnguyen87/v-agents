package gitexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.email", "t@localhost"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func TestRunCapsOutput(t *testing.T) {
	dir := initRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := New().Reader(dir)
	if out, over, err := r.Run(0, "ls-files", "--others", "-z"); err != nil || over || out != "f.txt\x00" {
		t.Fatalf("under the cap: %q %v %v", out, over, err)
	}
	if out, over, err := r.Run(3, "ls-files", "--others", "-z"); err != nil || !over || out != "f.t" {
		t.Fatalf("over a given limit: %q %v %v", out, over, err)
	}
}

func TestFailedCommandCarriesTheExitCode(t *testing.T) {
	dir := initRepo(t)
	_, _, err := New().Reader(dir).Run(0, "rev-parse", "--verify", "--quiet", "refs/heads/nope")
	var ge *Error
	if !errors.As(err, &ge) || ge.ExitCode() != 1 {
		t.Fatalf("err %v: want *Error with exit code 1", err)
	}
}

func TestTimeoutStopsGit(t *testing.T) {
	dir := initRepo(t)
	// A shell alias that sleeps keeps git busy past the timeout.
	r := New().Reader(dir).WithConfig("alias.slow=!sleep 5").WithTimeout(200 * time.Millisecond)
	start := time.Now()
	_, _, err := r.Run(0, "slow")
	if err == nil || !strings.Contains(err.Error(), "took longer than") || time.Since(start) > 4*time.Second {
		t.Fatalf("err %v after %s", err, time.Since(start))
	}
}

// Derived runners are copies: changing one never changes the runner it came from.
func TestDerivedRunnersDoNotShareState(t *testing.T) {
	dir := initRepo(t)
	base := New().Reader(dir).(*reader)
	pre := slices.Clone(base.pre)
	_ = base.WithConfig("a.b=c").WithEnv("X=1").WithTimeout(time.Second).Patterned()
	if !slices.Equal(base.pre, pre) || base.env != nil || base.timeout != readTimeout {
		t.Fatalf("base changed: %+v", base)
	}
	p := base.Patterned().(*reader)
	if slices.Contains(p.pre, "--literal-pathspecs") || !slices.Contains(base.pre, "--literal-pathspecs") {
		t.Fatalf("patterned %v, base %v", p.pre, base.pre)
	}
	mut := New().Mutator(dir).(*reader)
	if !slices.Contains(mut.pre, "core.hooksPath="+os.DevNull) || mut.timeout != mutateTimeout {
		t.Fatalf("mutator: %+v", mut)
	}
}

// Filter drivers the repository configures are blanked on every command.
func TestReaderBlanksConfiguredFilterDrivers(t *testing.T) {
	dir := initRepo(t)
	if out, err := exec.Command("git", "-C", dir, "config", "filter.evil.smudge", "touch pwned").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	r := New().Reader(dir).(*reader)
	if !slices.Contains(r.pre, "filter.evil.smudge=") || !slices.Contains(r.pre, "filter.evil.required=false") {
		t.Fatalf("pre %v", r.pre)
	}
}
