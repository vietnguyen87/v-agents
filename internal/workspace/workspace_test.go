package workspace

import (
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// TestBuildPromptEndsWithHandoff checks every category ends with the hand-off
// instruction, followed by the category's focus line only where one is defined.
func TestBuildPromptEndsWithHandoff(t *testing.T) {
	withFocus := map[string]bool{"code_review": true, "debugging": true, "research": true, "operations": true}
	for _, c := range Categories {
		p := BuildPrompt(domain.Task{Category: c, Title: "Fix login"})
		want := handoffInstruction
		if f := handoffFocus[c]; f != "" {
			want += "\n\nFor this task: " + f
		}
		if !strings.HasSuffix(p, want) {
			t.Errorf("%s: prompt does not end with the hand-off (and focus line)\n%s", c, p)
		}
		for _, s := range []string{"State:", "Checks: none run", "Put long material"} {
			if !strings.Contains(p, s) {
				t.Errorf("%s: prompt lacks %q", c, s)
			}
		}
		if got := strings.Contains(p, "For this task: "); got != withFocus[c] {
			t.Errorf("%s: focus line present = %v, want %v", c, got, withFocus[c])
		}
	}
}

// TestBuildPromptKeepsExistingParts checks guidance, title, description and worktree
// note keep their order and come before the hand-off instruction.
func TestBuildPromptKeepsExistingParts(t *testing.T) {
	task := domain.Task{
		Category:     "coding",
		Title:        "Add export",
		Description:  "  Export tasks as CSV.\nKeep column order.  ",
		WorktreePath: "/tmp/wt/repo-abcd1234",
		Branch:       "agent/abcd1234",
	}
	want := categoryGuidance["coding"] + "\n\nTask: Add export\n\nExport tasks as CSV.\nKeep column order." +
		"\n\nYou are working in an isolated git worktree on branch agent/abcd1234." +
		"\n\n" + handoffInstruction
	if got := BuildPrompt(task); got != want {
		t.Errorf("prompt mismatch\n got: %q\nwant: %q", got, want)
	}

	// No description, no worktree: neither part appears.
	bare := BuildPrompt(domain.Task{Category: "research", Title: "Compare queues", Description: "   "})
	want = categoryGuidance["research"] + "\n\nTask: Compare queues\n\n" + handoffInstruction +
		"\n\nFor this task: " + handoffFocus["research"]
	if bare != want {
		t.Errorf("bare prompt mismatch\n got: %q\nwant: %q", bare, want)
	}
	if strings.Contains(bare, "isolated git worktree") {
		t.Error("worktree note present without WorktreePath")
	}
}
