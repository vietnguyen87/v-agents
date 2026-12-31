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
		for _, s := range []string{
			"State:", "Checks: none run", "Put long material",
			"Run each check you report as a command of its own", "not piped into tail, head or grep",
			"not chained with other commands", "a temporary file outside the repository",
		} {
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

// TestBuildPromptListsAcceptanceCriteria checks the numbered list follows the description
// and the hand-off instruction gets one more line asking about each number.
func TestBuildPromptListsAcceptanceCriteria(t *testing.T) {
	task := domain.Task{
		Category:           "debugging",
		Title:              "Fix login",
		Description:        "Users are logged out after a minute.",
		AcceptanceCriteria: []string{"A session lasts 30 minutes", "The <b>login</b> test passes"},
		WorktreePath:       "/tmp/wt/my-app-abcd1234",
		Branch:             "agent/abcd1234",
	}
	want := categoryGuidance["debugging"] + "\n\nTask: Fix login\n\nUsers are logged out after a minute." +
		"\n\nAcceptance criteria:\n1. A session lasts 30 minutes\n2. The <b>login</b> test passes" +
		"\n\nYou are working in an isolated git worktree on branch agent/abcd1234." +
		"\n\n" + handoffInstruction +
		"\n\nAcceptance criteria: answer each number above: met, not met or not checked, with the check that shows it." +
		"\n\nFor this task: " + handoffFocus["debugging"]
	if got := BuildPrompt(task); got != want {
		t.Errorf("prompt mismatch\n got: %q\nwant: %q", got, want)
	}

	// Without a description the list follows the title.
	got := BuildPrompt(domain.Task{Category: "coding", Title: "Add export", AcceptanceCriteria: []string{"CSV has a header row"}})
	if !strings.Contains(got, "Task: Add export\n\nAcceptance criteria:\n1. CSV has a header row\n\n"+handoffInstruction) {
		t.Errorf("criteria without description misplaced:\n%s", got)
	}
}

// TestBuildPromptWithoutCriteriaIsUnchanged pins the prompt of a task without acceptance
// criteria, nil or empty, to the text it had before criteria existed.
func TestBuildPromptWithoutCriteriaIsUnchanged(t *testing.T) {
	want := categoryGuidance["coding"] + "\n\nTask: Add export\n\nExport tasks as CSV." +
		"\n\n" + handoffInstruction
	for _, criteria := range [][]string{nil, {}} {
		got := BuildPrompt(domain.Task{Category: "coding", Title: "Add export", Description: "Export tasks as CSV.", AcceptanceCriteria: criteria})
		if got != want {
			t.Errorf("criteria %#v: prompt changed\n got: %q\nwant: %q", criteria, got, want)
		}
		if strings.Contains(got, "Acceptance criteria") {
			t.Errorf("criteria %#v: prompt mentions acceptance criteria", criteria)
		}
	}
}
