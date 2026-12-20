package task

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestCreateValidatesAcceptanceCriteria(t *testing.T) {
	m := newTestManager(t)
	ten := make([]string, 10)
	for i := range ten {
		ten[i] = "criterion"
	}
	cases := []struct {
		name     string
		criteria []string
		want     []string // stored criteria when accepted
		wantErr  string   // "" = accepted
	}{
		{"none", nil, nil, ""},
		{"empty list", []string{}, nil, ""},
		{"trimmed", []string{"  tests pass  "}, []string{"tests pass"}, ""},
		{"control characters become spaces", []string{"line one\nline two\tend\x07"}, []string{"line one line two end"}, ""},
		{"HTML kept as text", []string{"<script>alert(1)</script>"}, []string{"<script>alert(1)</script>"}, ""},
		{"ten", ten, ten, ""},
		{"300 characters", []string{strings.Repeat("é", 300)}, []string{strings.Repeat("é", 300)}, ""},
		{"eleven", append(slices.Clone(ten), "one more"), nil, "at most 10 acceptance criteria"},
		{"301 characters", []string{strings.Repeat("é", 301)}, nil, "acceptance criterion 1 must be 1-300 characters"},
		{"empty", []string{"ok", ""}, nil, "acceptance criterion 2 must be 1-300 characters"},
		{"only spaces and controls", []string{" \n\t "}, nil, "acceptance criterion 1 must be"},
	}
	for _, c := range cases {
		tk, err := m.Create(context.Background(), CreateRequest{Title: c.name, WorkingDir: t.TempDir(), Provider: "claude",
			AcceptanceCriteria: c.criteria}, "tester")
		switch {
		case c.wantErr == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%s: error %v, want %q", c.name, err, c.wantErr)
		case c.wantErr == "":
			if got := worldOf(m).task(tk.ID).AcceptanceCriteria; !slices.Equal(got, c.want) {
				t.Errorf("%s: stored %q, want %q", c.name, got, c.want)
			}
		}
	}
}

// The criteria are in the prompt of the first launch and of a restart (a new session); a
// resumed conversation gets no prompt, so it keeps them only in its own context.
func TestAcceptanceCriteriaReachEveryNewSession(t *testing.T) {
	m := newTestManager(t)
	prov := providersOf(m).byID["claude"].(*fakeProvider)
	prov.resume = true
	ctx := context.Background()
	tk, err := m.Create(ctx, CreateRequest{Title: "Fix login", WorkingDir: t.TempDir(), Provider: "claude",
		AcceptanceCriteria: []string{"A session lasts 30 minutes", "The login test passes"}, Start: true}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	const list = "Acceptance criteria:\n1. A session lasts 30 minutes\n2. The login test passes"
	if first := prov.launches[len(prov.launches)-1]; !strings.Contains(first.Prompt, list) {
		t.Fatalf("first launch prompt lacks the criteria:\n%s", first.Prompt)
	}

	// Ended without a provider session: Resume restarts with a new prompt.
	if _, err := m.Cancel(ctx, tk.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Resume(ctx, tk.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if restart := prov.launches[len(prov.launches)-1]; restart.ResumeSessionID != "" || !strings.Contains(restart.Prompt, list) {
		t.Fatalf("restart: resume id %q, prompt lacks the criteria:\n%s", restart.ResumeSessionID, restart.Prompt)
	}

	// With a provider session, Resume continues that conversation without a prompt.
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
	if resumed := prov.launches[len(prov.launches)-1]; resumed.ResumeSessionID != "conv-1" || resumed.Prompt != "" {
		t.Fatalf("resume: id %q prompt %q, want conv-1 and no prompt", resumed.ResumeSessionID, resumed.Prompt)
	}
}
