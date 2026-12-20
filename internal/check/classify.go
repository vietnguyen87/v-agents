// Package check recognises test, build and lint commands in the shell text an agent ran,
// and decides whether the command's exit status is the check's own.
package check

import (
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vietnguyen87/v-agents/internal/security"
)

// Kinds of check.
const (
	KindTest  = "test"
	KindBuild = "build"
	KindLint  = "lint"
)

// maxCheckRunes caps the stored check text.
const maxCheckRunes = 200

// Match is the check found in a shell command.
type Match struct {
	Kind  string // test | build | lint
	Check string // the check's words without env prefixes or redirections, redacted, capped
	// Clean is true when the whole command's exit status is the check's: the check is the
	// last statement, not piped or backgrounded, and only `cd …` or plain env assignments
	// precede it, joined by && or newlines, with no loop or condition anywhere.
	Clean bool
	// AfterCd is true when a cd runs before the check: a non-zero status of a clean
	// command may then be the cd's, with the check never run.
	AfterCd bool
}

// statement is one simple command of a shell line.
type statement struct {
	words  []string // unquoted words
	joiner string   // operator before it: "", "&&", "||", ";", "\n", "&"
	piped  bool     // part of a | pipeline
	bg     bool     // ended by a lone &
}

// Rule adds a command to the checks recognised for one repository.
type Rule struct {
	Command string
	Kind    string
}

// Classify finds the last built-in check in raw. It returns false when there is none.
func Classify(raw string) (Match, bool) {
	return ClassifyWithRules(raw, nil)
}

// ClassifyWithRules also considers repository rules after built-in checks.
func ClassifyWithRules(raw string, rules []Rule) (Match, bool) {
	stmts := split(raw, 1)
	last := -1
	var kind string
	var words []string
	for i, s := range stmts {
		if k, w := match(s.words, rules); k != "" {
			last, kind, words = i, k, w
		}
	}
	if last < 0 {
		return Match{}, false
	}
	afterCd := false
	for _, s := range stmts[:last] {
		afterCd = afterCd || isCd(s.words)
	}
	return Match{Kind: kind, Check: render(words), Clean: clean(stmts, last), AfterCd: afterCd}, true
}

// clean applies the Match.Clean rule to the statement at idx.
func clean(stmts []statement, idx int) bool {
	if idx != len(stmts)-1 || stmts[idx].piped || stmts[idx].bg {
		return false
	}
	for i, s := range stmts {
		if len(s.words) > 0 && controlWords[s.words[0]] {
			return false
		}
		if i == 0 {
			continue
		}
		if s.joiner != "&&" && s.joiner != "\n" {
			return false
		}
	}
	for _, s := range stmts[:idx] {
		if s.piped || s.bg || !(isCd(s.words) || allAssignments(s.words)) {
			return false
		}
	}
	return true
}

// controlWords make the exit status depend on shell logic rather than the check.
var controlWords = map[string]bool{"for": true, "while": true, "until": true, "if": true, "case": true, "select": true, "!": true}

func isCd(w []string) bool { return len(w) > 0 && w[0] == "cd" }

func allAssignments(w []string) bool {
	if len(w) == 0 {
		return false
	}
	for _, x := range w {
		// A command substitution runs a command whose status the statement takes.
		if !assignRe.MatchString(x) || strings.Contains(x, "$(") || strings.Contains(x, "`") {
			return false
		}
	}
	return true
}

var assignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// match returns the check kind of one statement and its words without prefixes, or "".
func match(words []string, rules []Rule) (string, []string) {
	w := stripPrefixes(words)
	if len(w) == 0 {
		return "", nil
	}
	tool := filepath.Base(w[0])
	arg := func(i int) string {
		if i < len(w) {
			return w[i]
		}
		return ""
	}
	// lastGoal returns the kind of the last known goal or task (mvn clean install, gradle
	// clean test), skipping the task after -x/--exclude-task.
	lastGoal := func(goals map[string]string) string {
		k := ""
		for i := 1; i < len(w); i++ {
			if w[i] == "-x" || w[i] == "--exclude-task" {
				i++
				continue
			}
			if g, ok := goals[w[i]]; ok {
				k = g
			}
		}
		return k
	}
	kind := ""
	switch tool {
	case "go":
		kind = map[string]string{"test": KindTest, "build": KindBuild, "vet": KindLint}[arg(1)]
	case "npm", "pnpm", "yarn":
		script := arg(1)
		if script == "run" {
			script = arg(2)
		}
		kind = map[string]string{"test": KindTest, "build": KindBuild, "lint": KindLint}[script]
	case "make":
		kind = map[string]string{"test": KindTest, "build": KindBuild}[arg(1)]
	case "pytest":
		kind = KindTest
	case "python", "python3":
		if arg(1) == "-m" && arg(2) == "pytest" {
			kind = KindTest
		}
	case "cargo":
		kind = map[string]string{"test": KindTest, "build": KindBuild}[arg(1)]
	case "mvn":
		kind = lastGoal(map[string]string{"test": KindTest, "verify": KindTest, "package": KindBuild, "install": KindBuild})
	case "gradle", "gradlew":
		kind = lastGoal(map[string]string{"test": KindTest, "build": KindBuild})
	case "tsc":
		kind = KindBuild
	case "golangci-lint":
		kind = KindLint
	}
	if kind == "" && len(rules) > 0 {
		command := strings.TrimPrefix(strings.Join(w, " "), "./")
		for _, rule := range rules {
			prefix := strings.TrimPrefix(rule.Command, "./")
			if command == prefix || strings.HasPrefix(command, prefix+" ") {
				return rule.Kind, w
			}
		}
	}
	if kind == "" {
		return "", nil
	}
	return kind, w
}

// stripPrefixes drops leading env assignments and wrappers that keep the check's exit
// status (env, time, npx, pnpm exec), plus loop/condition words so a check inside one is
// still found (Clean is false there anyway).
func stripPrefixes(w []string) []string {
	for len(w) > 0 {
		switch {
		case assignRe.MatchString(w[0]):
			w = w[1:]
		case w[0] == "env" || w[0] == "npx" || w[0] == "do" || w[0] == "then" || w[0] == "else" || w[0] == "!":
			w = w[1:]
		case w[0] == "time":
			w = w[1:]
			if len(w) > 0 && w[0] == "-p" {
				w = w[1:]
			}
		case w[0] == "pnpm" && len(w) > 1 && w[1] == "exec":
			w = w[2:]
		default:
			return w
		}
	}
	return w
}

// redirRe matches a redirection word; a bare operator takes the next word as its target.
var (
	redirRe   = regexp.MustCompile(`^[0-9]*(>>|>&|>|<|&>>|&>)`)
	redirBare = regexp.MustCompile(`^[0-9]*(>>|>&|>|<|&>>|&>)$`)
)

// render joins the check's words without redirections, quoting words that need it, then
// redacts and caps the text.
func render(w []string) string {
	var out []string
	for i := 0; i < len(w); i++ {
		if redirRe.MatchString(w[i]) {
			if redirBare.MatchString(w[i]) {
				i++ // the target file
			}
			continue
		}
		out = append(out, maskSensitive(quote(w[i])))
	}
	s := strings.ToValidUTF8(security.Redact(strings.Join(out, " ")), "\uFFFD")
	if r := []rune(s); len(r) > maxCheckRunes {
		s = string(r[:maxCheckRunes])
	}
	return s
}

// keyValueRe finds key=value pairs inside a word (DB_PASSWORD=x, --token=x, -X main.key=x).
var keyValueRe = regexp.MustCompile(`([A-Za-z0-9_.\-]+)=([^\s'"]*)`)

// maskSensitive hides the value of a key=value pair whose key names a secret.
func maskSensitive(w string) string {
	return keyValueRe.ReplaceAllStringFunc(w, func(kv string) string {
		k, _, _ := strings.Cut(kv, "=")
		if security.IsSensitiveKey(k) {
			return k + "=[REDACTED]"
		}
		return kv
	})
}

func quote(w string) string {
	if w != "" && !strings.ContainsAny(w, " \t\n'\"\\$`|&;<>()*?[]{}#~") {
		return w
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}

// shellRe names shells whose `-c script` is unwrapped; shellFlagRe matches -c, -lc, -ec….
var (
	shellRe     = regexp.MustCompile(`^(sh|bash|zsh)$`)
	shellFlagRe = regexp.MustCompile(`^-[a-z]*c$`)
)

// split lexes a shell line into statements. Quotes, escapes, $(…) and backticks stay
// inside words; ( and ) are transparent; one level of `sh -c 'script'` is unwrapped when
// depth allows.
func split(s string, depth int) []statement {
	var (
		stmts []statement
		cur   statement
		word  strings.Builder
		inW   bool
	)
	endWord := func() {
		if inW {
			cur.words = append(cur.words, word.String())
			word.Reset()
			inW = false
		}
	}
	endStmt := func(nextJoiner string) {
		endWord()
		if len(cur.words) > 0 {
			stmts = append(stmts, cur)
		}
		cur = statement{joiner: nextJoiner}
	}
	// setJoiner records an operator: it ends the statement, or, when the statement is
	// empty (after a ")"), replaces the joiner the next statement will get.
	setJoiner := func(op string) {
		endWord()
		if len(cur.words) == 0 {
			// "a &&<newline>b" continues the list: the newline must not hide the operator.
			if op != "\n" || (cur.joiner != "&&" && cur.joiner != "||" && cur.joiner != "|") {
				cur.joiner = op
			}
			return
		}
		endStmt(op)
	}
	// Heredocs whose bodies start after the current line.
	type heredoc struct {
		delim string
		dash  bool
	}
	var docs []heredoc
	n := len(s)
	for i := 0; i < n; i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < n:
			if s[i+1] == '\n' { // line continuation
				endWord()
				i++
				continue
			}
			word.WriteByte(s[i+1])
			inW = true
			i++
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				j = n - i - 1
			}
			word.WriteString(s[i+1 : i+1+j])
			inW = true
			i += j + 1
		case c == '"':
			j := i + 1
			for j < n && s[j] != '"' {
				if s[j] == '\\' && j+1 < n {
					j++
				}
				j++
			}
			word.WriteString(strings.ReplaceAll(s[i+1:min(j, n)], `\"`, `"`))
			inW = true
			i = j
		case c == '`':
			end := n
			if j := strings.IndexByte(s[i+1:], '`'); j >= 0 {
				end = i + 1 + j + 1
			}
			word.WriteString(s[i:end])
			inW = true
			i = end - 1
		case c == '$' && i+1 < n && s[i+1] == '(':
			j, d := i+2, 1
			for j < n && d > 0 {
				switch s[j] {
				case '(':
					d++
				case ')':
					d--
				}
				j++
			}
			word.WriteString(s[i:j])
			inW = true
			i = j - 1
		case c == '#' && !inW:
			for i < n && s[i] != '\n' {
				i++
			}
			i--
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		case c == '\n':
			setJoiner("\n")
			// Skip heredoc bodies: their lines are input text, never commands.
			for len(docs) > 0 && i+1 < n {
				end := strings.IndexByte(s[i+1:], '\n')
				line := s[i+1:]
				if end >= 0 {
					line = s[i+1 : i+1+end]
				}
				line = strings.TrimSuffix(line, "\r")
				if docs[0].dash {
					line = strings.TrimLeft(line, "\t")
				}
				if line == docs[0].delim {
					docs = docs[1:]
				}
				if end < 0 {
					i = n
					break
				}
				i += end + 1
			}
		case c == '<' && i+1 < n && s[i+1] == '<' && !(i+2 < n && s[i+2] == '<') && !(inW && strings.HasSuffix(word.String(), "<")):
			// Heredoc operator (not a <<< here-string): read its delimiter, unquoted.
			endWord()
			j := i + 2
			d := heredoc{}
			if j < n && s[j] == '-' {
				d.dash = true
				j++
			}
			for j < n && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			var delim strings.Builder
			for j < n && !strings.ContainsRune(" \t\n;&|<>()", rune(s[j])) {
				if s[j] != '\'' && s[j] != '"' && s[j] != '\\' {
					delim.WriteByte(s[j])
				}
				j++
			}
			if delim.Len() > 0 {
				d.delim = delim.String()
				docs = append(docs, d)
			}
			i = j - 1
		case c == ';':
			setJoiner(";")
		case c == '&':
			switch {
			case i+1 < n && s[i+1] == '&':
				setJoiner("&&")
				i++
			case i+1 < n && s[i+1] == '>': // &> redirection
				word.WriteByte(c)
				inW = true
			case inW && strings.HasSuffix(word.String(), ">") || inW && strings.HasSuffix(word.String(), "<"): // 2>&1
				word.WriteByte(c)
			default:
				endWord()
				if len(cur.words) > 0 {
					cur.bg = true
				}
				setJoiner("&")
			}
		case c == '|':
			if i+1 < n && s[i+1] == '|' {
				setJoiner("||")
				i++
				continue
			}
			if i+1 < n && s[i+1] == '&' {
				i++
			}
			endWord()
			if len(cur.words) > 0 {
				cur.piped = true
				endStmt("|")
			} else if len(stmts) > 0 {
				stmts[len(stmts)-1].piped = true // ( … ) | x
				cur.joiner = "|"
			}
			cur.piped = true
		case c == '(':
			endWord()
			if len(cur.words) > 0 { // odd syntax: treat as a separator
				endStmt(cur.joiner)
			}
		case c == ')':
			endStmt("")
		default:
			word.WriteByte(c)
			inW = true
		}
	}
	endStmt("")
	if depth > 0 {
		stmts = unwrapShells(stmts, depth)
	}
	return stmts
}

// unwrapShells replaces `sh|bash|zsh -c|-lc 'script'` statements with the script's own
// statements, which inherit the outer joiner, pipe and background flags.
func unwrapShells(stmts []statement, depth int) []statement {
	var out []statement
	for _, s := range stmts {
		w := stripPrefixes(s.words)
		if len(w) < 3 || !shellRe.MatchString(filepath.Base(w[0])) || !shellFlagRe.MatchString(w[1]) {
			out = append(out, s)
			continue
		}
		inner := split(w[2], depth-1)
		if len(inner) == 0 {
			out = append(out, s)
			continue
		}
		inner[0].joiner = s.joiner
		if s.piped {
			for i := range inner {
				inner[i].piped = true
			}
		}
		if s.bg {
			inner[len(inner)-1].bg = true
		}
		out = append(out, inner...)
	}
	return out
}
