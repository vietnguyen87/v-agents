package task

import (
	"errors"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// gitFacts is a GitFacts fake: the repository has the objects listed, the branch starts
// listed, and a HEAD unless head is empty.
type gitFacts struct {
	objects map[string]bool
	starts  map[string]string // branch -> commit it was created at
	head    string
}

func (g gitFacts) IsGitRepo(string) bool               { return true }
func (g gitFacts) Toplevel(dir string) (string, error) { return dir, nil }
func (g gitFacts) CurrentBranch(string) string         { return "main" }
func (g gitFacts) ObjectExists(_, rev string) bool     { return g.objects[rev] }
func (g gitFacts) EmptyTree(string) string             { return "empty-tree" }
func (g gitFacts) HeadOrEmptyTree(dir string) string   { return g.head }
func (g gitFacts) BranchStart(_, b string) (string, error) {
	if s, ok := g.starts[b]; ok {
		return s, nil
	}
	return "", errors.New("unknown branch")
}
func (g gitFacts) HeadCommit(string) (string, error) {
	if g.head == "" {
		return "", errors.New("no commit yet")
	}
	return g.head, nil
}

// diffTarget falls back from the recorded base to the branch start, then HEAD, then the
// empty tree of a repository without commits.
func TestDiffTargetFallbacks(t *testing.T) {
	dir := t.TempDir()
	wt := domain.Task{WorkingDir: dir, WorktreePath: dir, Branch: "pa/x"}
	withBase := func(b string) domain.Task { c := wt; c.BaseCommit = b; return c }
	for _, tc := range []struct {
		name         string
		git          gitFacts
		task         domain.Task
		base, source string
		note         bool
	}{
		{"recorded base", gitFacts{objects: map[string]bool{"b1": true}, head: "h"}, withBase("b1"), "b1", BaseTaskStart, false},
		{"base missing, branch start", gitFacts{objects: map[string]bool{"s1": true}, starts: map[string]string{"pa/x": "s1"}, head: "h"},
			withBase("gone"), "s1", BaseBranchStart, true},
		{"branch start commit gone, HEAD", gitFacts{starts: map[string]string{"pa/x": "s1"}, head: "h"}, wt, "h", BaseHead, true},
		{"branch unknown, HEAD", gitFacts{head: "h"}, wt, "h", BaseHead, true},
		{"no commit, empty tree", gitFacts{}, wt, "empty-tree", BaseHead, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tg, err := diffTarget(tc.git, tc.task)
			if err != nil {
				t.Fatal(err)
			}
			if tg.dir != dir || tg.base != tc.base || tg.source != tc.source || (tg.note != "") != tc.note {
				t.Fatalf("got %+v, want base %s from %s (note %v)", tg, tc.base, tc.source, tc.note)
			}
		})
	}
	if _, err := diffTarget(gitFacts{}, domain.Task{WorkingDir: dir + "/gone"}); !errors.Is(err, ErrWorkdirGone) {
		t.Fatalf("missing folder: %v", err)
	}
}
