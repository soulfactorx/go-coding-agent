package term

import (
	"bytes"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// Key is one keyboard event. For printable input and pastes, Text is set and
// Name is "" or "paste". Otherwise Name is something like "enter", "ctrl+c",
// "alt+left" or "shift+tab".
type Key struct{ Name, Text string }

// ReadKeys decodes input from r and sends keys to the returned channel, which
// is closed at EOF.
func ReadKeys(r io.Reader) <-chan Key {
	chunks := make(chan []byte)
	go func() {
		defer close(chunks)
		for {
			buf := make([]byte, 4096)
			n, err := r.Read(buf)
			if n > 0 {
				chunks <- buf[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	keys := make(chan Key, 64)
	go func() {
		defer close(keys)
		var buf []byte
		for {
			var timeout <-chan time.Time
			if len(buf) > 0 && !bytes.HasPrefix(buf, pasteStart) {
				// A lone ESC is the Escape key unless more follows promptly.
				timeout = time.After(40 * time.Millisecond)
			}
			final := false
			select {
			case c, open := <-chunks:
				if !open {
					return
				}
				buf = append(buf, c...)
			case <-timeout:
				final = true
			}
			for len(buf) > 0 {
				k, n := parseKey(buf, final)
				if n == 0 {
					break
				}
				buf = buf[n:]
				if k != (Key{}) {
					keys <- k
				}
			}
		}
	}()
	return keys
}

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
)

// parseKey decodes the first key in b and returns its length, or 0 when more
// input is needed. final means no more input is coming for now.
func parseKey(b []byte, final bool) (Key, int) {
	c := b[0]
	switch {
	case c == 0x1b:
		return parseEscape(b, final)
	case c == '\r':
		return Key{Name: "enter"}, 1
	case c == '\n':
		return Key{Name: "ctrl+j"}, 1
	case c == '\t':
		return Key{Name: "tab"}, 1
	case c == 0x7f || c == 0x08:
		return Key{Name: "backspace"}, 1
	case c == 0:
		return Key{}, 1
	case c < 0x1b:
		return Key{Name: "ctrl+" + string(rune('a'+c-1))}, 1
	case c < 0x20:
		return Key{}, 1
	}
	if !utf8.FullRune(b) && !final {
		return Key{}, 0
	}
	r, n := utf8.DecodeRune(b)
	if r == utf8.RuneError && n == 1 {
		return Key{}, 1
	}
	return Key{Text: string(r)}, n
}

func parseEscape(b []byte, final bool) (Key, int) {
	if len(b) == 1 {
		if final {
			return Key{Name: "esc"}, 1
		}
		return Key{}, 0
	}
	if bytes.HasPrefix(b, pasteStart) {
		end := bytes.Index(b, pasteEnd)
		if end < 0 {
			return Key{}, 0
		}
		t := string(b[len(pasteStart):end])
		t = strings.ReplaceAll(strings.ReplaceAll(t, "\r\n", "\n"), "\r", "\n")
		return Key{Name: "paste", Text: strings.ToValidUTF8(t, "")}, end + len(pasteEnd)
	}
	switch b[1] {
	case '[':
		for i := 2; i < len(b); i++ {
			if b[i] >= 0x40 && b[i] <= 0x7e {
				return csiKey(string(b[2:i]), b[i]), i + 1
			}
		}
		if final {
			return Key{}, len(b)
		}
		return Key{}, 0
	case 'O':
		if len(b) < 3 {
			if final {
				return Key{}, 2
			}
			return Key{}, 0
		}
		return csiKey("", b[2]), 3
	case 0x1b:
		return Key{Name: "esc"}, 1
	}
	k, n := parseKey(b[1:], final)
	if n == 0 {
		return Key{}, 0
	}
	if k.Name == "" {
		k.Name = k.Text
		k.Text = ""
	}
	if k.Name == "" {
		return Key{}, n + 1
	}
	return Key{Name: "alt+" + k.Name}, n + 1
}

func csiKey(params string, final byte) Key {
	p := strings.Split(params, ";")
	num := func(i int) int {
		n := 0
		if i < len(p) {
			for _, c := range p[i] {
				if c < '0' || c > '9' {
					break // ignore sub-parameters
				}
				n = min(n*10+int(c-'0'), 1<<22)
			}
		}
		return n
	}
	name, mod := "", num(1)
	switch final {
	case 'A':
		name = "up"
	case 'B':
		name = "down"
	case 'C':
		name = "right"
	case 'D':
		name = "left"
	case 'H':
		name = "home"
	case 'F':
		name = "end"
	case 'Z':
		return Key{Name: "shift+tab"}
	case '~':
		switch num(0) {
		case 1, 7:
			name = "home"
		case 3:
			name = "delete"
		case 4, 8:
			name = "end"
		case 5:
			name = "pageup"
		case 6:
			name = "pagedown"
		case 27: // xterm modifyOtherKeys
			name = codepoint(num(2))
		}
	case 'u': // kitty keyboard protocol
		name = codepoint(num(0))
	}
	if name == "" {
		return Key{}
	}
	if mod > 0 {
		mod--
	}
	if mod&4 != 0 {
		name = "ctrl+" + name
	}
	if mod&2 != 0 {
		name = "alt+" + name
	}
	if mod&1 != 0 {
		name = "shift+" + name
	}
	return Key{Name: name}
}

func codepoint(n int) string {
	switch n {
	case 13:
		return "enter"
	case 9:
		return "tab"
	case 27:
		return "esc"
	case 127:
		return "backspace"
	}
	if n > 32 && n < 0x110000 {
		return string(rune(n))
	}
	return ""
}
