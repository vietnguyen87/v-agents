package codex

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/terminal"
)

type hookGroup struct {
	Matcher string `toml:"matcher"`
	Hooks   []struct {
		Type    string `toml:"type"`
		Command string `toml:"command"`
		Timeout int    `toml:"timeout"`
	} `toml:"hooks"`
}

// overrides parses every `-c key=value` pair in argv the way Codex does (value as TOML).
func overrides(t *testing.T, argv []string) map[string][]hookGroup {
	t.Helper()
	out := map[string][]hookGroup{}
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] != "-c" || !strings.HasPrefix(argv[i+1], "hooks.") {
			continue
		}
		key, val, _ := strings.Cut(argv[i+1], "=")
		var doc struct{ V []hookGroup }
		if err := toml.Unmarshal([]byte("V = "+val), &doc); err != nil {
			t.Fatalf("%s is not valid TOML: %v", argv[i+1], err)
		}
		out[strings.TrimPrefix(key, "hooks.")] = doc.V
	}
	return out
}

func TestLaunchRegistersHooksWithTOMLQuoting(t *testing.T) {
	// The hostd path may contain spaces and quotes; the command must survive TOML parsing intact.
	cmd := func(ev string) string {
		return terminal.ShellQuote(`/Users/me/Craft Anything/"x"\it's/hostd`) + " hook --provider codex --event " + ev
	}
	p := &Provider{Path: "codex"}
	l, err := p.Launch(agent.LaunchRequest{TaskID: "t", Prompt: "do it", Mode: agent.ModeInteractive,
		ApprovalTimeout: 5 * time.Minute, HookCommand: cmd})
	if err != nil {
		t.Fatal(err)
	}
	if l.Argv[0] != "codex" || l.Argv[len(l.Argv)-1] != "do it" {
		t.Fatalf("argv = %v", l.Argv)
	}
	hooks := overrides(t, l.Argv)
	if len(hooks) != len(hookEvents) {
		t.Fatalf("got hooks for %d events, want %d: %v", len(hooks), len(hookEvents), l.Argv)
	}
	for _, ev := range hookEvents {
		g := hooks[ev]
		if len(g) != 1 || len(g[0].Hooks) != 1 || g[0].Hooks[0].Type != "command" || g[0].Hooks[0].Command != cmd(ev) {
			t.Fatalf("hook %s = %+v", ev, g)
		}
	}
	if pr := hooks["PermissionRequest"][0]; pr.Hooks[0].Timeout != 315 || pr.Matcher != "*" {
		t.Fatalf("PermissionRequest hook = %+v, want timeout 315 and matcher *", pr)
	}
	if got := hooks["SessionEnd"][0].Hooks[0].Timeout; got != sessionEndTimeout {
		t.Fatalf("SessionEnd timeout = %d, want %d (Codex clamps larger values)", got, sessionEndTimeout)
	}
	if got := hooks["Stop"][0].Hooks[0].Timeout; got != 10 {
		t.Fatalf("Stop timeout = %d", got)
	}
	if slices.ContainsFunc(l.Argv, func(a string) bool { return strings.HasPrefix(a, "approval_policy=") }) {
		t.Fatalf("approval policy must be left to the user's Codex config: %v", l.Argv)
	}
}

func TestLaunchArgvOrder(t *testing.T) {
	hook := func(ev string) string { return "hostd hook --event " + ev }
	p := &Provider{Path: "codex", ApprovalPolicy: "on-request"}

	h, _ := p.Launch(agent.LaunchRequest{Mode: agent.ModeHeadless, ResumeSessionID: "abc", Prompt: "go", HookCommand: hook})
	exec := slices.Index(h.Argv, "exec")
	if !h.Headless || exec < 0 || slices.Contains(h.Argv[exec:], "-c") {
		t.Fatalf("-c options must precede exec: %v", h.Argv)
	}
	if got := h.Argv[exec:]; !slices.Equal(got, []string{"exec", "resume", "abc", "--json", "--", "go"}) {
		t.Fatalf("headless tail = %v", got)
	}
	if !slices.Contains(h.Argv, `approval_policy="on-request"`) {
		t.Fatalf("approval policy missing: %v", h.Argv)
	}

	i, _ := p.Launch(agent.LaunchRequest{Mode: agent.ModeInteractive, ResumeSessionID: "abc", HookCommand: hook})
	if got := i.Argv[len(i.Argv)-3:]; i.Headless || !slices.Equal(got, []string{"resume", "abc", "--no-alt-screen"}) {
		t.Fatalf("interactive resume argv = %v", i.Argv)
	}
	if i.ProviderSessionID != "abc" || h.ProviderSessionID != "abc" {
		t.Fatalf("resume must keep the provider session id: %q %q", i.ProviderSessionID, h.ProviderSessionID)
	}
}

func TestLaunchWithoutHookCommandAddsNoOverrides(t *testing.T) {
	l, err := (&Provider{Path: "codex"}).Launch(agent.LaunchRequest{Mode: agent.ModeInteractive, Prompt: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Argv, []string{"codex", "--no-alt-screen", "--", "hi"}) {
		t.Fatalf("argv = %v", l.Argv)
	}
}

// A prompt starting with "-" (a pasted bullet list) must reach Codex as the prompt, not as
// an option: without "--" codex-cli exits with "unexpected argument".
func TestLaunchSeparatesDashPromptFromOptions(t *testing.T) {
	p := &Provider{Path: "codex"}
	const prompt = "- fix the login bug\n- add a test"
	for _, req := range []agent.LaunchRequest{
		{Mode: agent.ModeInteractive, Prompt: prompt},
		{Mode: agent.ModeInteractive, Prompt: prompt, ResumeSessionID: "abc"},
		{Mode: agent.ModeHeadless, Prompt: prompt},
		{Mode: agent.ModeHeadless, Prompt: prompt, ResumeSessionID: "abc"},
	} {
		l, err := p.Launch(req)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Argv[len(l.Argv)-2:]; !slices.Equal(got, []string{"--", prompt}) {
			t.Fatalf("mode %s resume %q: argv = %v", req.Mode, req.ResumeSessionID, l.Argv)
		}
	}
}

func TestTOMLString(t *testing.T) {
	for _, s := range []string{"plain", `a "q" b`, `back\slash`, "tab\tnl\n", "ünïcode"} {
		var doc struct{ V string }
		if err := toml.Unmarshal([]byte("V = "+tomlString(s)), &doc); err != nil || doc.V != s {
			t.Fatalf("tomlString(%q) = %s -> %q, %v", s, tomlString(s), doc.V, err)
		}
	}
}

func TestDetectPromptRecognisesStartupScreens(t *testing.T) {
	p := &Provider{}
	cases := []struct {
		screen, kind string
	}{
		{"  Hooks need review\n  6 hooks are new or changed\n› 1. Review", "codex_hooks_review"},
		{"> You are in /tmp/wt\n  Trust this folder?\n  1. Yes, continue", "codex_folder_trust"},
		{"• Working (3s • esc to interrupt)\n› Run the tests", ""},
	}
	for _, c := range cases {
		got, ok := p.DetectPrompt(c.screen)
		if ok != (c.kind != "") || got.Kind != c.kind {
			t.Errorf("screen %q: got %q ok=%v, want %q", c.screen, got.Kind, ok, c.kind)
		}
		if ok && got.Label == "" {
			t.Errorf("prompt %s has no label for the alert", got.Kind)
		}
	}
}

// A model reaches Codex as -m after the subcommand and an effort as
// -c model_reasoning_effort=<TOML string> beside the approval policy, on every launch form.
func TestLaunchArgvWithModelAndEffort(t *testing.T) {
	p := &Provider{Path: "codex", ApprovalPolicy: "on-request"}
	pre := []string{"codex", "-c", `approval_policy="on-request"`, "-c", `model_reasoning_effort="high"`}
	cases := []struct {
		name string
		req  agent.LaunchRequest
		tail []string
	}{
		{"interactive", agent.LaunchRequest{Mode: agent.ModeInteractive, Prompt: "go"},
			[]string{"--no-alt-screen", "-m", "my-model", "--", "go"}},
		{"interactive resume", agent.LaunchRequest{Mode: agent.ModeInteractive, ResumeSessionID: "abc"},
			[]string{"resume", "abc", "--no-alt-screen", "-m", "my-model"}},
		{"headless", agent.LaunchRequest{Mode: agent.ModeHeadless, Prompt: "go"},
			[]string{"exec", "--json", "-m", "my-model", "--", "go"}},
		{"headless resume", agent.LaunchRequest{Mode: agent.ModeHeadless, ResumeSessionID: "abc", Prompt: "go"},
			[]string{"exec", "resume", "abc", "--json", "-m", "my-model", "--", "go"}},
	}
	for _, c := range cases {
		c.req.Model, c.req.Effort = "my-model", "high"
		l, err := p.Launch(c.req)
		if err != nil {
			t.Fatal(err)
		}
		if want := append(slices.Clone(pre), c.tail...); !slices.Equal(l.Argv, want) {
			t.Errorf("%s: argv = %q\nwant %q", c.name, l.Argv, want)
		}
	}
}

// A value with a quote and a semicolon stays one argv element: literal for -m, and a TOML
// string that Codex parses back to the same text for the effort override.
func TestLaunchModelAndEffortStayOneArgument(t *testing.T) {
	const v = `x";y`
	l, _ := (&Provider{Path: "codex"}).Launch(agent.LaunchRequest{Mode: agent.ModeInteractive, Model: v, Effort: v})
	m := slices.Index(l.Argv, "-m")
	if m < 0 || l.Argv[m+1] != v {
		t.Fatalf("model not passed whole: %q", l.Argv)
	}
	var effort string
	for i := 0; i < len(l.Argv)-1; i++ {
		if l.Argv[i] == "-c" && strings.HasPrefix(l.Argv[i+1], "model_reasoning_effort=") {
			var doc struct{ V string }
			if err := toml.Unmarshal([]byte("V = "+strings.TrimPrefix(l.Argv[i+1], "model_reasoning_effort=")), &doc); err != nil {
				t.Fatalf("%s is not valid TOML: %v", l.Argv[i+1], err)
			}
			effort = doc.V
		}
	}
	if effort != v {
		t.Fatalf("effort parsed back as %q, want %q (argv %q)", effort, v, l.Argv)
	}
}
