package task

import (
	"context"
	"strings"
	"testing"
)

// takesModelAndEffort makes the test manager's claude provider take a model and two efforts.
func takesModelAndEffort(m *Manager) *fakeProvider {
	prov := providersOf(m).byID["claude"].(*fakeProvider)
	prov.model, prov.efforts = true, []string{"low", "high"}
	return prov
}

func TestCreateValidatesModelAndEffort(t *testing.T) {
	m := newTestManager(t)
	takesModelAndEffort(m)
	cases := []struct {
		name, model, effort, provider string
		wantErr                       string // "" = accepted
	}{
		{"both empty", "", "", "claude", ""},
		{"listed effort", "opus", "high", "claude", ""},
		{"quote and semicolon", `my"model;x`, "", "claude", ""},
		{"surrounding spaces trimmed", "  opus  ", " low ", "claude", ""},
		{"100 characters", strings.Repeat("m", 100), "", "claude", ""},
		{"101 characters", strings.Repeat("m", 101), "", "claude", "model must be 1-100 characters"},
		{"inner space", "claude opus", "", "claude", "model must be"},
		{"tab", "opus\tx", "", "claude", "model must be"},
		{"control character", "opus\x07", "", "claude", "model must be"},
		{"leading dash", "--dangerously-skip-permissions", "", "claude", `must not start with "-"`},
		{"effort leading dash", "", "-x", "claude", `effort must be`},
		{"effort not listed", "", "max", "claude", `provider claude does not take effort "max" (allowed: low, high)`},
		{"provider takes no model", "opus", "", "codex", "provider codex does not take a model"},
		{"provider takes no effort", "", "low", "codex", "provider codex does not take an effort"},
	}
	for _, c := range cases {
		tk, err := m.Create(context.Background(), CreateRequest{Title: c.name, WorkingDir: t.TempDir(), Provider: c.provider,
			Model: c.model, Effort: c.effort}, "tester")
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error %v, want %q", c.name, err, c.wantErr)
		case c.wantErr == "":
			stored := worldOf(m).task(tk.ID)
			if stored.Model != strings.TrimSpace(c.model) || stored.Effort != strings.TrimSpace(c.effort) {
				t.Errorf("%s: stored model %q effort %q", c.name, stored.Model, stored.Effort)
			}
		}
	}
}

// The stored model and effort go to the agent at launch and again at resume.
func TestLaunchAndResumeUseTheTaskModelAndEffort(t *testing.T) {
	m := newTestManager(t)
	prov := takesModelAndEffort(m)
	ctx := context.Background()
	tk, err := m.Create(ctx, CreateRequest{Title: "Pick a model", WorkingDir: t.TempDir(), Provider: "claude",
		Model: "opus", Effort: "low", Start: true}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if first := prov.launches[len(prov.launches)-1]; first.Model != "opus" || first.Effort != "low" || first.ResumeSessionID != "" {
		t.Fatalf("launch request %+v", first)
	}
	// Finish the run with a known conversation, then resume it.
	w := worldOf(m)
	stored := w.task(tk.ID)
	stored.ProviderSessionID = "conv-1"
	w.putTask(stored)
	if _, err := m.Cancel(ctx, tk.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resume(ctx, tk.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if last := prov.launches[len(prov.launches)-1]; last.ResumeSessionID != "conv-1" || last.Model != "opus" || last.Effort != "low" {
		t.Fatalf("resume request %+v: want the stored model and effort", last)
	}
}
