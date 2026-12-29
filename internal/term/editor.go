package term

import "strings"

// Editor is a multi-line text input with history.
type Editor struct {
	text    []rune
	pos     int
	goal    int // column to aim for when moving vertically, -1 if unset
	history []string
	hist    int    // index into history; len(history) means the draft
	draft   string // unsent text while browsing history
	width   int
}

// NewEditor returns an empty editor.
func NewEditor() *Editor { return &Editor{goal: -1, width: 80} }

func (e *Editor) String() string { return string(e.text) }

// Set replaces the text and puts the cursor at the end.
func (e *Editor) Set(s string) {
	e.text = []rune(s)
	e.pos = len(e.text)
	e.goal = -1
	e.hist = len(e.history)
}

// Remember adds s to the history.
func (e *Editor) Remember(s string) {
	if n := len(e.history); s != "" && (n == 0 || e.history[n-1] != s) {
		e.history = append(e.history, s)
	}
	e.hist = len(e.history)
}

// BeforeCursor returns the text left of the cursor.
func (e *Editor) BeforeCursor() string { return string(e.text[:e.pos]) }

// Insert adds s at the cursor.
func (e *Editor) Insert(s string) {
	r := []rune(s)
	e.text = append(e.text[:e.pos:e.pos], append(r, e.text[e.pos:]...)...)
	e.pos += len(r)
	e.goal = -1
}

// DeleteBefore removes n runes left of the cursor.
func (e *Editor) DeleteBefore(n int) { e.cut(max(0, e.pos-n), e.pos) }

func (e *Editor) cut(from, to int) {
	e.text = append(e.text[:from:from], e.text[to:]...)
	e.pos = from
	e.goal = -1
}

// Handle applies an editing key and reports whether it was one.
func (e *Editor) Handle(k Key) bool {
	if k.Text != "" {
		t := k.Text
		if k.Name == "paste" {
			t = Clean(strings.ReplaceAll(t, "\t", "    "))
		}
		e.Insert(t)
		return true
	}
	goal := -1
	switch k.Name {
	case "ctrl+j", "shift+enter":
		e.Insert("\n")
	case "backspace", "ctrl+h", "shift+backspace":
		if e.pos > 0 {
			e.cut(e.prev(), e.pos)
		}
	case "delete", "ctrl+d":
		if e.pos < len(e.text) {
			p := e.pos
			e.cut(p, e.next())
		}
	case "left", "ctrl+b":
		e.pos = e.prev()
	case "right", "ctrl+f":
		e.pos = e.next()
	case "alt+left", "ctrl+left", "alt+b":
		e.pos = e.wordLeft()
	case "alt+right", "ctrl+right", "alt+f":
		for e.pos < len(e.text) && isSpace(e.text[e.pos]) {
			e.pos++
		}
		for e.pos < len(e.text) && !isSpace(e.text[e.pos]) {
			e.pos++
		}
	case "home", "ctrl+a":
		for e.pos > 0 && e.text[e.pos-1] != '\n' {
			e.pos--
		}
	case "end", "ctrl+e":
		e.pos = e.lineEnd()
	case "ctrl+u":
		from := e.pos
		for from > 0 && e.text[from-1] != '\n' {
			from--
		}
		e.cut(from, e.pos)
	case "ctrl+k":
		p, end := e.pos, e.lineEnd()
		if end == p && end < len(e.text) {
			end++
		}
		e.cut(p, end)
	case "ctrl+w", "alt+backspace":
		e.cut(e.wordLeft(), e.pos)
	case "up", "ctrl+p":
		goal = e.vertical(-1)
	case "down", "ctrl+n":
		goal = e.vertical(1)
	default:
		return false
	}
	e.goal = goal
	return true
}

func isSpace(r rune) bool { return r == ' ' || r == '\n' }

// prev and next step over zero-width runes, so that combining marks and
// decomposed Hangul syllables move and delete as a unit.
func (e *Editor) prev() int {
	p := max(0, e.pos-1)
	for p > 0 && e.text[p] != '\n' && RuneWidth(e.text[p]) == 0 {
		p--
	}
	return p
}

func (e *Editor) next() int {
	p := min(len(e.text), e.pos+1)
	for p < len(e.text) && e.text[p] != '\n' && RuneWidth(e.text[p]) == 0 {
		p++
	}
	return p
}

func (e *Editor) wordLeft() int {
	p := e.pos
	for p > 0 && isSpace(e.text[p-1]) {
		p--
	}
	for p > 0 && !isSpace(e.text[p-1]) {
		p--
	}
	return p
}

func (e *Editor) lineEnd() int {
	p := e.pos
	for p < len(e.text) && e.text[p] != '\n' {
		p++
	}
	return p
}

// cell is the screen position of a rune index.
type cell struct{ row, col int }

// layout computes the rows and the position of every index, the end included.
func (e *Editor) layout() (rows []string, at []cell) {
	var row strings.Builder
	r, c := 0, 0
	for _, ch := range e.text {
		w := RuneWidth(ch)
		if ch != '\n' && c+w > e.width {
			rows = append(rows, row.String())
			row.Reset()
			r, c = r+1, 0
		}
		at = append(at, cell{r, c})
		if ch == '\n' {
			rows = append(rows, row.String())
			row.Reset()
			r, c = r+1, 0
			continue
		}
		row.WriteRune(ch)
		c += w
	}
	if c >= e.width {
		rows = append(rows, row.String())
		row.Reset()
		r, c = r+1, 0
	}
	return append(rows, row.String()), append(at, cell{r, c})
}

// vertical moves by one visual row, or through the history at the edges.
func (e *Editor) vertical(d int) int {
	rows, at := e.layout()
	cur := at[e.pos]
	target := cur.row + d
	if target < 0 || target >= len(rows) {
		e.browse(d)
		return -1
	}
	goal := e.goal
	if goal < 0 {
		goal = cur.col
	}
	best := -1
	for i, c := range at {
		if c.row == target && (c.col <= goal || best < 0) {
			best = i
		}
	}
	if best >= 0 {
		e.pos = best
	}
	return goal
}

func (e *Editor) browse(d int) {
	n := e.hist + d
	if n < 0 || n > len(e.history) {
		return
	}
	if e.hist == len(e.history) {
		e.draft = string(e.text)
	}
	t := e.draft
	if n < len(e.history) {
		t = e.history[n]
	}
	e.text = []rune(t)
	e.pos = len(e.text)
	e.hist = n
}

// View lays the text out for width and returns its rows and the cursor.
func (e *Editor) View(width int) (rows []string, row, col int) {
	e.width = max(2, width)
	rows, at := e.layout()
	return rows, at[e.pos].row, at[e.pos].col
}
