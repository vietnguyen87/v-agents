package task

import (
	"testing"

	"github.com/vietnguyen87/v-agents/internal/workspace"
)

func TestGuardedDiff(t *testing.T) {
	patterns := []string{"**/*_test.go", "scripts/gate.sh", ".github/workflows/**", "scripts/run *.sh", "missing/**", "**/also_test.go"}
	for _, tc := range []struct {
		status, name, old string
		want              bool
	}{
		{"modified", "root_test.go", "", true},
		{"deleted", "a/b/also_test.go", "", true},
		{"renamed", "plain.go", "a/old_test.go", true},
		{"renamed", "scripts/gate.sh", "plain", true},
		{"type_changed", ".github/workflows/sub/build.yml", "", true},
		{"modified", "scripts/run all.sh", "", true},
		{"modified", "scripts/run all/sub.sh", "", false},
		{"modified", "other/scripts/gate.sh", "", false},
		{"modified", "plain.go", "", false},
		{"untracked", "root_test.go", "", false},
		{"added", "root_test.go", "", false},
		{"copied", "root_test.go", "scripts/gate.sh", false},
	} {
		files := []workspace.FileChange{{Status: tc.status, Path: tc.name, OldPath: tc.old}}
		n := markGuarded(files, patterns)
		if files[0].Guarded != tc.want || (n == 1) != tc.want || n > 1 {
			t.Errorf("%+v: count %d, file %+v", tc, n, files[0])
		}
	}
}

func TestGuardedKind(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    workspace.FileChange
		want string
	}{
		{"modified, only additions", workspace.FileChange{Status: "modified", Additions: 3}, GuardedAddedOnly},
		{"modified, no line counts", workspace.FileChange{Status: "modified"}, GuardedAddedOnly},
		{"modified with deletions", workspace.FileChange{Status: "modified", Additions: 3, Deletions: 1}, GuardedRemoved},
		{"deleted", workspace.FileChange{Status: "deleted"}, GuardedRemoved},
		{"renamed, no line change", workspace.FileChange{Status: "renamed", OldPath: "old_test.go"}, GuardedRemoved},
		{"type changed", workspace.FileChange{Status: "type_changed"}, GuardedRemoved},
		{"binary", workspace.FileChange{Status: "modified", Binary: true}, GuardedRemoved},
	} {
		tc.f.Path = "a_test.go"
		files := []workspace.FileChange{tc.f}
		if n := markGuarded(files, []string{"**/*_test.go"}); n != 1 || files[0].GuardedKind != tc.want {
			t.Errorf("%s: count %d, kind %q, want %q", tc.name, n, files[0].GuardedKind, tc.want)
		}
	}
	files := []workspace.FileChange{{Status: "modified", Path: "plain.go", Deletions: 2}}
	markGuarded(files, []string{"**/*_test.go"})
	if files[0].GuardedKind != "" {
		t.Errorf("unguarded file got kind %q", files[0].GuardedKind)
	}
}
