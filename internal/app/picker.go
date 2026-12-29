package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/soulfactorx/go-coding-agent/internal/term"
)

type item struct {
	label  string
	choose func()
}

// picker is a filterable list shown in place of the editor.
type picker struct {
	title  string
	items  []item
	filter string
	sel    int
}

func newPicker(title string, items []item) *picker { return &picker{title: title, items: items} }

func (p *picker) matches() []item {
	var out []item
	words := strings.Fields(strings.ToLower(p.filter))
next:
	for _, it := range p.items {
		l := strings.ToLower(it.label)
		for _, w := range words {
			if !strings.Contains(l, w) {
				continue next
			}
		}
		out = append(out, it)
	}
	return out
}

// key handles one key and reports whether the picker is finished.
func (p *picker) key(k term.Key) bool {
	m := p.matches()
	switch k.Name {
	case "esc", "ctrl+c":
		return true
	case "enter":
		if p.sel < len(m) {
			m[p.sel].choose()
			return true
		}
	case "up", "ctrl+p":
		p.sel = max(0, p.sel-1)
	case "down", "ctrl+n":
		p.sel = max(0, min(len(m)-1, p.sel+1))
	case "pageup":
		p.sel = max(0, p.sel-10)
	case "pagedown":
		p.sel = max(0, min(len(m)-1, p.sel+10))
	case "backspace":
		if r := []rune(p.filter); len(r) > 0 {
			p.filter, p.sel = string(r[:len(r)-1]), 0
		}
	case "", "paste":
		p.filter += strings.ReplaceAll(term.Clean(k.Text), "\n", " ")
		p.sel = 0
	}
	return false
}

func (p *picker) view(width, height int) []string {
	rows := []string{term.Truncate(term.Bold+p.title+term.Reset+": "+p.filter, width)}
	m := p.matches()
	from := max(0, min(p.sel-height/2, len(m)-height))
	for i := from; i < len(m) && i < from+height; i++ {
		l := term.Clean(strings.ReplaceAll(m[i].label, "\n", " "))
		if i == p.sel {
			l = term.Cyan + "> " + l + term.Reset
		} else {
			l = "  " + l
		}
		rows = append(rows, term.Truncate(l, width))
	}
	if len(m) == 0 {
		rows = append(rows, term.Dim+"  no matches"+term.Reset)
	} else if len(m) > height {
		rows = append(rows, term.Truncate(term.Dim+fmt.Sprintf("  %d of %d", p.sel+1, len(m))+term.Reset, width))
	}
	return rows
}

func unmarshalLoose(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

func jsonObject(key, value string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{key: value})
	return b
}
