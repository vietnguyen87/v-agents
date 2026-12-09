package terminal

import (
	"strconv"
	"strings"
)

// CleanTerminalLog turns a raw pipe-pane log into readable text. The log is the byte
// stream a full-screen program used to draw (cursor jumps, erases, mode switches,
// OSC/DCS strings), not a finished screen, so this is a best-effort text extraction,
// not terminal emulation: every control sequence is removed, line breaks are kept,
// cursor moves to another row become a single line break and horizontal moves become
// a space so words do not run together. Overwritten frames (spinners, redraws) still
// appear one after another.
// With keepSGR, colour/style sequences (CSI ... m) are kept for client rendering.
func CleanTerminalLog(raw string, keepSGR bool) string {
	var b strings.Builder
	b.Grow(len(raw) / 2)
	row := -1     // last known cursor row from an absolute move; -1 when unknown
	pending := "" // separator owed before the next printed text
	wrote := false
	sep := func(s string) {
		if s == "\n" || pending == "" {
			pending = s
		}
	}
	emit := func(s string) {
		if wrote && pending != "" {
			b.WriteString(pending)
		}
		pending = ""
		wrote = true
		b.WriteString(s)
	}

	for i := 0; i < len(raw); {
		c := raw[i]
		switch {
		case c == 0x1b:
			i = skipEscape(raw, i, func(final byte, params string) {
				switch final {
				case 'm':
					if keepSGR {
						b.WriteString("\x1b[" + params + "m")
					}
				case 'H', 'f': // cursor position row;col
					r := 1
					if p, _, _ := strings.Cut(params, ";"); p != "" {
						r, _ = strconv.Atoi(p)
					}
					if r != row {
						sep("\n")
					} else {
						sep(" ")
					}
					row = r
				case 'A', 'B', 'E', 'F', 'd': // vertical moves
					row = -1
					sep("\n")
				case 'C', 'G', '`': // horizontal moves
					sep(" ")
				}
			})
		case c == '\n': // real line breaks are kept as written, blank lines included
			row = -1
			pending = ""
			wrote = true
			b.WriteByte('\n')
			i++
		case c == '\r':
			if i+1 < len(raw) && raw[i+1] == '\n' {
				i++
				continue
			}
			sep("\n")
			i++
		case c == '\t':
			emit("\t")
			i++
		case c < 0x20 || c == 0x7f:
			i++ // BEL, backspace and other C0 controls
		default:
			j := i
			for j < len(raw) && raw[j] >= 0x20 && raw[j] != 0x7f && raw[j] != 0x1b {
				j++
			}
			emit(raw[i:j])
			i = j
		}
	}
	return b.String()
}

// skipEscape consumes one escape sequence starting at raw[i] (ESC) and returns the
// index after it. onCSI receives the final byte and parameter bytes of CSI sequences.
func skipEscape(raw string, i int, onCSI func(final byte, params string)) int {
	if i+1 >= len(raw) {
		return len(raw)
	}
	switch raw[i+1] {
	case '[': // CSI: parameter bytes 0x30-0x3f, intermediates 0x20-0x2f, final 0x40-0x7e
		j := i + 2
		for j < len(raw) && raw[j] >= 0x30 && raw[j] <= 0x3f {
			j++
		}
		params := raw[i+2 : j]
		for j < len(raw) && raw[j] >= 0x20 && raw[j] <= 0x2f {
			j++
		}
		if j >= len(raw) {
			return len(raw)
		}
		final := raw[j]
		// Only plain parameters are meaningful here; private forms (?, >, <, =) are modes.
		if j == i+2+len(params) && (params == "" || params[0] < 0x3c) {
			onCSI(final, params)
		}
		return j + 1
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: terminated by BEL or ESC \
		for j := i + 2; j < len(raw); j++ {
			if raw[j] == 0x07 {
				return j + 1
			}
			if raw[j] == 0x1b && j+1 < len(raw) && raw[j+1] == '\\' {
				return j + 2
			}
		}
		return len(raw)
	case '(', ')', '*', '+', '-', '.', '/', '#', '%', ' ': // charset/line-attribute: one more byte
		if i+2 < len(raw) {
			return i + 3
		}
		return len(raw)
	default: // two-byte escapes such as ESC = ESC > ESC 7 ESC 8 ESC M
		return i + 2
	}
}
