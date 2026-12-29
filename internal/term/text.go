package term

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SGR styles.
const (
	Reset  = "\x1b[0m"
	Bold   = "\x1b[1m"
	Dim    = "\x1b[2m"
	Italic = "\x1b[3m"
	Red    = "\x1b[31m"
	Green  = "\x1b[32m"
	Yellow = "\x1b[33m"
	Blue   = "\x1b[34m"
	Cyan   = "\x1b[36m"
)

var wide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115F, 1}, {0x231A, 0x231B, 1}, {0x23E9, 0x23EC, 1}, {0x23F0, 0x23F0, 1}, {0x23F3, 0x23F3, 1},
		{0x25FD, 0x25FE, 1}, {0x2614, 0x2615, 1}, {0x2648, 0x2653, 1}, {0x267F, 0x267F, 1}, {0x2693, 0x2693, 1},
		{0x26A1, 0x26A1, 1}, {0x26AA, 0x26AB, 1}, {0x26BD, 0x26BE, 1}, {0x26C4, 0x26C5, 1}, {0x26CE, 0x26CE, 1},
		{0x26D4, 0x26D4, 1}, {0x26EA, 0x26EA, 1}, {0x26F2, 0x26F3, 1}, {0x26F5, 0x26F5, 1}, {0x26FA, 0x26FA, 1},
		{0x26FD, 0x26FD, 1}, {0x2705, 0x2705, 1}, {0x270A, 0x270B, 1}, {0x2728, 0x2728, 1}, {0x274C, 0x274C, 1},
		{0x274E, 0x274E, 1}, {0x2753, 0x2755, 1}, {0x2757, 0x2757, 1}, {0x2795, 0x2797, 1}, {0x27B0, 0x27B0, 1},
		{0x27BF, 0x27BF, 1}, {0x2B1B, 0x2B1C, 1}, {0x2B50, 0x2B50, 1}, {0x2B55, 0x2B55, 1},
		{0x2E80, 0x303E, 1}, {0x3041, 0x33FF, 1}, {0x3400, 0x4DBF, 1}, {0x4E00, 0xA4CF, 1}, {0xA960, 0xA97F, 1},
		{0xAC00, 0xD7A3, 1}, {0xF900, 0xFAFF, 1}, {0xFE30, 0xFE6F, 1}, {0xFF00, 0xFF60, 1}, {0xFFE0, 0xFFE6, 1},
	},
	R32: []unicode.Range32{
		{0x16FE0, 0x18DFF, 1}, {0x1AFF0, 0x1B2FF, 1}, {0x1F004, 0x1F004, 1}, {0x1F0CF, 0x1F0CF, 1},
		{0x1F18E, 0x1F18E, 1}, {0x1F191, 0x1F19A, 1}, {0x1F200, 0x1F320, 1}, {0x1F32D, 0x1F335, 1},
		{0x1F337, 0x1F37C, 1}, {0x1F37E, 0x1F393, 1}, {0x1F3A0, 0x1F3CA, 1}, {0x1F3CF, 0x1F3D3, 1},
		{0x1F3E0, 0x1F3F0, 1}, {0x1F3F4, 0x1F3F4, 1}, {0x1F3F8, 0x1F43E, 1}, {0x1F440, 0x1F440, 1},
		{0x1F442, 0x1F4FC, 1}, {0x1F4FF, 0x1F53D, 1}, {0x1F54B, 0x1F54E, 1}, {0x1F550, 0x1F567, 1},
		{0x1F57A, 0x1F57A, 1}, {0x1F595, 0x1F596, 1}, {0x1F5A4, 0x1F5A4, 1}, {0x1F5FB, 0x1F64F, 1},
		{0x1F680, 0x1F6C5, 1}, {0x1F6CC, 0x1F6CC, 1}, {0x1F6D0, 0x1F6D2, 1}, {0x1F6D5, 0x1F6DF, 1},
		{0x1F6EB, 0x1F6EC, 1}, {0x1F6F4, 0x1F6FC, 1}, {0x1F7E0, 0x1F7EB, 1}, {0x1F90C, 0x1F9FF, 1},
		{0x1FA70, 0x1FAFF, 1}, {0x20000, 0x3FFFD, 1},
	},
}

// RuneWidth returns the number of terminal cells r occupies.
func RuneWidth(r rune) int {
	switch {
	case r < 0x20 || (r >= 0x7F && r < 0xA0):
		return 0
	case r < 0x300:
		return 1
	case r >= 0x1160 && r <= 0x11FF, r >= 0xD7B0 && r <= 0xD7FF: // conjoining Hangul vowels and finals
		return 0
	case r == 0x200B || r == 0x200D || (r >= 0xFE00 && r <= 0xFE0F), unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case unicode.Is(wide, r):
		return 2
	}
	return 1
}

// escLen returns the length of the CSI sequence at the start of s, or 0.
func escLen(s string) int {
	if !strings.HasPrefix(s, "\x1b[") {
		return 0
	}
	for i := 2; i < len(s); i++ {
		if s[i] >= 0x40 && s[i] <= 0x7E {
			return i + 1
		}
	}
	return len(s)
}

// Width returns the number of cells s occupies, ignoring styles.
func Width(s string) int {
	w := 0
	for len(s) > 0 {
		if n := escLen(s); n > 0 {
			s = s[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		w += RuneWidth(r)
		s = s[n:]
	}
	return w
}

// Wrap breaks s into rows of at most width cells, preferring spaces. Styles
// carry over to the following rows, and every row ends with styles reset.
func Wrap(s string, width int) []string {
	if width < 2 {
		width = 2
	}
	var rows []string
	for _, line := range strings.Split(s, "\n") {
		rows = append(rows, wrapLine(line, width)...)
	}
	return rows
}

func wrapLine(s string, width int) []string {
	var rows []string
	var row strings.Builder
	active := "" // styles in effect
	w := 0
	spaceAt, spaceW, spaceStyle := -1, 0, "" // state just after the last space
	styled := false
	finish := func(t string) {
		if styled {
			t += Reset
		}
		rows = append(rows, t)
	}
	for len(s) > 0 {
		if n := escLen(s); n > 0 {
			seq := s[:n]
			row.WriteString(seq)
			styled = true
			if seq == Reset || seq == "\x1b[m" {
				active = ""
			} else {
				active += seq
			}
			s = s[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		rw := RuneWidth(r)
		if w+rw > width {
			cur := row.String()
			row.Reset()
			if spaceAt > 0 && r != ' ' {
				finish(cur[:spaceAt])
				row.WriteString(spaceStyle + cur[spaceAt:])
				w -= spaceW
			} else {
				finish(cur)
				row.WriteString(active)
				w = 0
			}
			spaceAt = -1
			if r == ' ' {
				s = s[n:] // the break replaces the space
				continue
			}
			if w+rw > width { // the carried word itself fills the row
				finish(row.String())
				row.Reset()
				row.WriteString(active)
				w = 0
			}
		}
		row.WriteString(s[:n])
		w += rw
		s = s[n:]
		if r == ' ' {
			spaceAt, spaceW, spaceStyle = row.Len(), w, active
		}
	}
	finish(row.String())
	return rows
}

// Truncate shortens s to width cells, marking the cut with an ellipsis.
func Truncate(s string, width int) string {
	if Width(s) <= width {
		return s
	}
	if width < 1 {
		return ""
	}
	var b strings.Builder
	w := 0
	for len(s) > 0 {
		if n := escLen(s); n > 0 {
			b.WriteString(s[:n])
			s = s[n:]
			continue
		}
		r, n := utf8.DecodeRuneInString(s)
		if w+RuneWidth(r) > width-1 {
			break
		}
		b.WriteString(s[:n])
		w += RuneWidth(r)
		s = s[n:]
	}
	return b.String() + "…" + Reset
}

// Clean makes untrusted text safe to print: escape sequences and control
// characters are removed, tabs become spaces, and for lines that were redrawn
// with carriage returns only the final state is kept.
func Clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	lineStart := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i += skipEscape(s[i:])
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\n':
			b.WriteByte('\n')
			lineStart = b.Len()
		case r == '\r':
			if i+1 < len(s) {
				t := b.String()[:lineStart]
				b.Reset()
				b.WriteString(t)
			}
		case r == '\t':
			b.WriteString("    ")
		case r < 0x20 || (r >= 0x7F && r < 0xA0):
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069: // bidi overrides can disguise text
		default:
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

func skipEscape(s string) int {
	if len(s) < 2 {
		return len(s)
	}
	switch s[1] {
	case '[':
		return escLen(s)
	case ']', 'P', '_', '^', 'X': // string sequences end with BEL or ESC \
		for i := 2; i < len(s); i++ {
			if s[i] == 0x07 {
				return i + 1
			}
			if s[i] == 0x1b {
				if i+1 < len(s) && s[i+1] == '\\' {
					return i + 2
				}
				return i
			}
		}
		return len(s)
	case '(', ')', '#':
		return min(3, len(s))
	}
	return 2
}
