package command

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Intent is the structured command recognised in a natural-language request.
type Intent struct {
	Command    string            `json:"command"`
	Args       map[string]string `json:"args"`
	Language   string            `json:"language"` // "vi" or "en"
	Confidence float64           `json:"confidence"`
	Normalized string            `json:"normalized"`
}

// fold lowercases and strips Vietnamese diacritics ("hủy" -> "huy", "đ" -> "d").
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
		case r == 'đ':
			b.WriteRune('d')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var viMarks = regexp.MustCompile(`[àáạảãâầấậẩẫăằắặẳẵèéẹẻẽêềếệểễìíịỉĩòóọỏõôồốộổỗơờớợởỡùúụủũưừứựửữỳýỵỷỹđ]`)

var viWords = []string{"cho toi", "xem", "danh sach", "liet ke", "huy", "dung", "bat dau", "chay", "trang thai", "kiem tra",
	"may chu", "tai nguyen", "chi phi", "su dung", "mo ", "phien", "nhiem vu", "bao nhieu", "tinh trang", "kho "}

func detectLanguage(raw, folded string) string {
	if viMarks.MatchString(strings.ToLower(raw)) {
		return "vi"
	}
	for _, w := range viWords {
		if strings.Contains(folded, w) {
			return "vi"
		}
	}
	return "en"
}

var (
	taskIDRe = regexp.MustCompile(`\b([0-9a-f]{8}(?:-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})?)\b`)
	repoRe   = regexp.MustCompile(`(?:\brepo(?:sitory)?|\bkho(?: ma)?|\bproject|\bdu an)\s+([a-z0-9._-]{1,64})`)
)

type rule struct {
	command  string
	needsID  bool
	keywords []string
}

// Rules are checked in order; ID-bearing actions come before general queries.
var rules = []rule{
	{"cancel_task", true, []string{"cancel", "stop", "abort", "kill", "huy", "dung lai", "dung task", "dung nhiem vu", "ngung"}},
	{"start_task", true, []string{"start", "run", "launch", "begin", "bat dau", "chay", "khoi dong"}},
	{"open_session", true, []string{"open", "attach", "terminal", "session", "mo ", "phien", "ket noi"}},
	{"task_status", true, []string{"status", "progress", "how is", "inspect", "detail", "trang thai", "tinh trang", "tien do", "chi tiet", "xem"}},
	{"doctor", false, []string{"doctor", "health", "check repo", "repo health", "kiem tra repo", "kiem tra kho", "suc khoe", "kiem tra du an"}},
	{"usage", false, []string{"usage", "cost", "token", "spend", "bill", "chi phi", "su dung", "tieu thu", "bao nhieu tien", "luot dung"}},
	{"host_status", false, []string{"host", "server", "machine", "cpu", "ram", "memory", "disk", "resource", "may chu", "tai nguyen", "may tinh", "bo nho", "o dia", "tinh trang may"}},
	{"list_tasks", false, []string{"list", "tasks", "running", "active", "what is running", "danh sach", "liet ke", "cac task", "nhiem vu", "dang chay", "cong viec"}},
}

// Parse recognises a registered command in English or Vietnamese text. It returns
// an intent with Command == "" when nothing matches.
func Parse(text string) Intent {
	folded := " " + fold(strings.TrimSpace(text)) + " "
	in := Intent{Args: map[string]string{}, Language: detectLanguage(text, folded), Normalized: strings.TrimSpace(folded)}
	// A bare registered command name ("usage", "list_tasks abcd1234") is exact.
	fields := strings.Fields(folded)
	id := ""
	if m := taskIDRe.FindStringSubmatch(folded); m != nil {
		id = m[1]
	}
	if len(fields) > 0 {
		if _, ok := commandNames[fields[0]]; ok {
			in.Command, in.Confidence = fields[0], 1
			if id != "" {
				in.Args["task_id"] = id
			}
			if m := repoRe.FindStringSubmatch(folded); m != nil {
				in.Args["repo"] = m[1]
			} else if fields[0] == "doctor" && len(fields) > 1 {
				in.Args["repo"] = fields[1]
			}
			return in
		}
	}
	for _, r := range rules {
		if r.needsID && id == "" {
			continue
		}
		for _, k := range r.keywords {
			if strings.Contains(folded, " "+k) || strings.Contains(folded, k+" ") {
				in.Command = r.command
				in.Confidence = 0.8
				if id != "" && r.needsID {
					in.Args["task_id"] = id
				}
				if r.command == "doctor" {
					if m := repoRe.FindStringSubmatch(folded); m != nil {
						in.Args["repo"] = m[1]
					}
				}
				return in
			}
		}
	}
	return in
}

var commandNames = map[string]struct{}{
	"usage": {}, "host_status": {}, "list_tasks": {}, "task_status": {}, "start_task": {}, "cancel_task": {}, "open_session": {}, "doctor": {},
}
