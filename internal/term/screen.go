package term

import (
	"fmt"
	"io"
	"strings"
)

// Screen draws a small live area below the terminal's normal scrollback.
// Finished output is printed once and then belongs to the terminal, so
// scrolling, searching and copying keep working.
type Screen struct {
	W             io.Writer
	Width, Height int

	live []string
	row  int // cursor row within the live area
	// dirty means the rows on screen can no longer be trusted.
	dirty bool
}

// Resize records a new size. The terminal has already reflowed what is on
// screen, so the position of the live area is recomputed for the new width.
func (s *Screen) Resize(w, h int) {
	if w != s.Width && w > 0 {
		above := 0
		for i, l := range s.live {
			if i == s.row {
				break
			}
			above += max(1, (Width(l)+w-1)/w)
		}
		s.row = above
	}
	s.Width, s.Height, s.dirty = w, h, true
}

// Draw prints commit above the live area and redraws the live area with the
// cursor at the given row and column. Every row must fit the width.
func (s *Screen) Draw(commit, live []string, row, col int) {
	if limit := max(1, s.Height-1); len(live) > limit {
		cut := min(len(live)-limit, row)
		live = live[cut:]
		row -= cut
		if len(live) > limit {
			live = live[:limit]
		}
	}
	var b strings.Builder
	b.WriteString("\x1b[?2026h\x1b[?25l\r")
	if s.row > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", s.row)
	}
	for _, l := range commit {
		b.WriteString("\x1b[2K" + l + "\r\n")
	}
	redraw := s.dirty || len(commit) > 0 || len(live) < len(s.live)
	if redraw {
		b.WriteString("\x1b[J")
	}
	for i, l := range live {
		if i > 0 {
			b.WriteString("\r\n")
		}
		// Unchanged rows are skipped when nothing above them moved.
		if redraw || i >= len(s.live) || s.live[i] != l {
			b.WriteString("\x1b[2K" + l)
		}
	}
	b.WriteString("\x1b[0m")
	if up := len(live) - 1 - row; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	b.WriteString("\r")
	if col > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", col)
	}
	b.WriteString("\x1b[?25h\x1b[?2026l")
	s.live = append([]string(nil), live...)
	s.row, s.dirty = row, false
	_, _ = io.WriteString(s.W, b.String())
}
