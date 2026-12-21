package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Lines come without their newline, across the reader's buffer; a line over maxLine is
// skipped whole and the next one still read; a last line without a newline is read; empty
// lines are not.
func TestEachLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.jsonl")
	big := strings.Repeat("b", 200<<10)
	body := "first\n\n" + big + "\n" + strings.Repeat("m", 100<<10) + "\nlast"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := EachLine(path, 150<<10, func(l []byte) { got = append(got, string(l)) }); err != nil {
		t.Fatal(err)
	}
	want := []string{"first", strings.Repeat("m", 100<<10), "last"}
	if !slices.Equal(got, want) {
		t.Fatalf("lines %d %v", len(got), func() []int {
			n := []int{}
			for _, g := range got {
				n = append(n, len(g))
			}
			return n
		}())
	}
	if err := EachLine(filepath.Join(t.TempDir(), "none"), 10, func([]byte) {}); err == nil {
		t.Fatal("a missing file must be an error")
	}
}

// Matching regular files under the root are listed with their size; a missing root is none.
func TestWalkSessionFiles(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "a", "b"), 0o700)
	os.WriteFile(filepath.Join(root, "a", "b", "s.jsonl"), []byte("xyz"), 0o600)
	os.WriteFile(filepath.Join(root, "a", "notes.txt"), []byte("x"), 0o600)
	os.Symlink(filepath.Join(root, "a", "b", "s.jsonl"), filepath.Join(root, "link.jsonl"))
	got, err := WalkSessionFiles(root, func(n string) bool { return strings.HasSuffix(n, ".jsonl") })
	if err != nil || len(got) != 1 || got[0].Size != 3 || filepath.Base(got[0].Path) != "s.jsonl" {
		t.Fatalf("files %+v, %v", got, err)
	}
	if got, err := WalkSessionFiles(filepath.Join(root, "none"), func(string) bool { return true }); got != nil || err != nil {
		t.Fatalf("missing root: %+v, %v", got, err)
	}
}
