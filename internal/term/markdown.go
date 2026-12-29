package term

import (
	"regexp"
	"strings"
)

// Markdown styles text one line at a time, which suits streaming output. It
// highlights structure and leaves the source readable and copyable.
type Markdown struct{ fence string }

var (
	inlineCode = regexp.MustCompile("`[^`]+`")
	strong     = regexp.MustCompile(`\*\*([^*\s][^*]*)\*\*`)
	heading    = regexp.MustCompile(`^#{1,6} `)
	bullet     = regexp.MustCompile(`^(\s*)[-*+] `)
)

// Line styles the next complete line.
func (m *Markdown) Line(l string) string {
	t := strings.TrimSpace(l)
	if m.fence != "" {
		if strings.HasPrefix(t, m.fence) && strings.Trim(t, m.fence[:1]) == "" {
			m.fence = ""
			return Dim + l + Reset
		}
		return Cyan + l + Reset
	}
	for _, f := range []string{"```", "~~~"} {
		if strings.HasPrefix(t, f) {
			n := len(t) - len(strings.TrimLeft(t, f[:1]))
			m.fence = t[:n]
			return Dim + l + Reset
		}
	}
	if heading.MatchString(l) {
		return Bold + l + Reset
	}
	if strings.HasPrefix(t, "> ") {
		return Dim + l + Reset
	}
	l = bullet.ReplaceAllString(l, "$1• ")
	// Style outside of inline code only.
	var b strings.Builder
	last := 0
	for _, loc := range inlineCode.FindAllStringIndex(l, -1) {
		b.WriteString(strong.ReplaceAllString(l[last:loc[0]], Bold+"$1"+Reset))
		b.WriteString(Cyan + l[loc[0]+1:loc[1]-1] + Reset)
		last = loc[1]
	}
	b.WriteString(strong.ReplaceAllString(l[last:], Bold+"$1"+Reset))
	return b.String()
}
