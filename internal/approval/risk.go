package approval

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Pure helpers: how a request is classified, which part of it the user reviews and how
// it is shown. None of them touch storage or the clock.

var highRisk = regexp.MustCompile(`(?i)(\brm\s+-[a-z]*[rf]|\bsudo\b|\bgit\s+push\b|--force\b|\bgit\s+reset\s+--hard|\bdrop\s+(table|database)\b|\bkubectl\b|\bterraform\s+(apply|destroy)|\bchmod\s+-R|\bmkfs|\bdd\s+if=|curl[^|]*\|\s*(ba)?sh|\bssh\b|\bscp\b|\.env\b|credentials|secret|id_rsa|\bmerge\b)`)

// inboxWidth is the longest target the Inbox shows whole on one line.
const inboxWidth = 120

// Risk classifies a requested action as low, medium or high. Besides known dangerous
// commands, anything hard to read in full on a phone is high: several lines, more than
// 200 characters, characters that render as nothing or reorder text, or a long run of
// spaces that can push the rest of a command out of view.
func Risk(action string, input map[string]any) string {
	target := Target(input)
	if highRisk.MatchString(action+" "+target) || strings.ContainsAny(target, "\n\r") ||
		utf8.RuneCountInString(target) > 200 || Invisible(target) || strings.Contains(target, "        ") {
		return "high"
	}
	switch strings.ToLower(action) {
	case "bash", "shell", "exec", "write", "edit", "multiedit", "notebookedit", "webfetch", "apply_patch": // apply_patch: Codex file edits
		return "medium"
	}
	return "low"
}

// riskOf is Risk, except that answering an agent question runs nothing: always low.
func riskOf(action string, input map[string]any) string {
	if action == AskUserQuestion {
		return "low"
	}
	return Risk(action, input)
}

// TargetFor is the target the user reviews for an action. An AskUserQuestion's target is its
// question texts, so the same call after it ran (its input then also holds the answers)
// yields the same target. Only that tool gets this: in any other tool's input a "questions"
// field is model-controlled text that must not stand in for what the tool does.
func TargetFor(action string, input map[string]any) string {
	if action == AskUserQuestion {
		qs, _ := input["questions"].([]any)
		texts := make([]string, 0, len(qs))
		for _, q := range qs {
			if m, ok := q.(map[string]any); ok {
				if s, ok := m["question"].(string); ok {
					texts = append(texts, s)
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, " / ")
		}
	}
	return Target(input)
}

// Target extracts the most meaningful resource description from tool input.
func Target(input map[string]any) string {
	for _, k := range []string{"command", "file_path", "path", "url", "pattern", "notebook_path"} {
		if v, ok := input[k].(string); ok && v != "" {
			return v
		}
	}
	if len(input) == 0 {
		return ""
	}
	raw, _ := json.Marshal(input)
	return string(raw)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// decorate fills the derived fields clients use to show a request.
func decorate(rec *domain.ApprovalRequest) {
	rec.TargetShown = Visible(rec.Target)
	rec.InboxFit = rec.Action != AskUserQuestion && !rec.InputCut && !strings.ContainsAny(rec.Target, "\n\r") &&
		utf8.RuneCountInString(rec.Target) <= inboxWidth && !Invisible(rec.Target)
}

// Describe renders a one-line summary for notifications: invisible characters as markers,
// line breaks as ⏎, cut at inboxWidth characters.
func Describe(rec domain.ApprovalRequest) string {
	t := []rune(strings.ReplaceAll(Visible(rec.Target), "\n", "⏎"))
	s := string(t)
	if len(t) > inboxWidth {
		s = string(t[:inboxWidth]) + "…"
	}
	if rec.Action == AskUserQuestion {
		return fmt.Sprintf("%s asks: %s", rec.Provider, s)
	}
	return fmt.Sprintf("%s wants to run %s: %s (risk %s)", rec.Provider, rec.Action, s, rec.RiskLevel)
}

// hidden reports characters a reader cannot see as what they are: everything that is not
// graphic (control characters except newline, format characters such as bidi overrides,
// isolates, zero-width space and joiners, word joiner, BOM and tags, private-use and
// unassigned code points, line and paragraph separators), spaces other than the plain
// space, default-ignorable fillers that render blank, variation selectors, the braille
// blank and bytes that are not UTF-8.
func hidden(r rune) bool {
	switch {
	case r == '\n' || r == ' ':
		return false
	case r == utf8.RuneError, r == 0x2800, !unicode.IsGraphic(r), unicode.Is(unicode.Zs, r),
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), unicode.Is(unicode.Variation_Selector, r):
		return true
	}
	return false
}

// Invisible reports whether s holds a character that does not show as itself.
func Invisible(s string) bool {
	return strings.IndexFunc(s, hidden) >= 0
}

// Visible returns s with every hidden character replaced by a marker (⟨TAB⟩, ⟨CR⟩,
// ⟨U+202E⟩); newlines and spaces are kept. A literal ⟨ is written as ⟨U+27E8⟩, so text in
// the command cannot pose as a marker.
func Visible(s string) string {
	if !Invisible(s) && !strings.ContainsRune(s, '⟨') {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("⟨TAB⟩")
		case r == '\r':
			b.WriteString("⟨CR⟩")
		case hidden(r) || r == '⟨':
			fmt.Fprintf(&b, "⟨U+%04X⟩", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
