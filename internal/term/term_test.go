package term

import (
	"io"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestWidthAndWrap(t *testing.T) {
	for s, w := range map[string]int{"abc": 3, "한글": 4, "\u1112\u1161\u11ab": 2, "e\u0301": 1, "🙂": 2, Red + "x" + Reset: 1} {
		if got := Width(s); got != w {
			t.Errorf("Width(%q) = %d, want %d", s, got, w)
		}
	}
	for _, c := range []struct {
		in   string
		w    int
		want []string
	}{
		{"hello big world", 10, []string{"hello big ", "world"}},
		{"가나다라마", 5, []string{"가나", "다라", "마"}},
		{"abcdefgh", 3, []string{"abc", "def", "gh"}},
		{"a\n\nb", 5, []string{"a", "", "b"}},
		{Red + "aaa bbb" + Reset, 4, []string{Red + "aaa " + Reset, Red + "bbb" + Reset + Reset}},
	} {
		if got := Wrap(c.in, c.w); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Wrap(%q) = %q", c.in, got)
		}
	}
	for w := 2; w < 30; w++ {
		for _, r := range Wrap("긴 단어가 섞인 문장 with averyveryverylongword 그리고 "+Bold+"스타일"+Reset, w) {
			if Width(r) > w {
				t.Fatalf("row %q is wider than %d", r, w)
			}
		}
	}
}

func TestClean(t *testing.T) {
	in := "a\x1b[31mb\x1b]0;title\x07c\x1b]52;c;x\x1b\\d\r\n10%\r100%\n\x00e\tf\u202e"
	if got := Clean(in); got != "abcd\n100%\ne    f" {
		t.Errorf("%q", got)
	}
}

func TestKeys(t *testing.T) {
	r, w := io.Pipe()
	keys := ReadKeys(r)
	send := func(s string) { _, _ = io.WriteString(w, s) }
	expect := func(want ...Key) {
		t.Helper()
		for _, k := range want {
			select {
			case got := <-keys:
				if got != k {
					t.Errorf("got %+v, want %+v", got, k)
				}
			case <-time.After(time.Second):
				t.Fatalf("timeout waiting for %+v", k)
			}
		}
	}
	send("a\xed\x95") // a split Hangul syllable
	send("\x9c\r")
	expect(Key{Text: "a"}, Key{Text: "한"}, Key{Name: "enter"})
	send("\x1b[A\x1b[1;5D\x1b\r\x1b[13;2u\x1b[Z\x7f\x03")
	expect(Key{Name: "up"}, Key{Name: "ctrl+left"}, Key{Name: "alt+enter"}, Key{Name: "shift+enter"}, Key{Name: "shift+tab"}, Key{Name: "backspace"}, Key{Name: "ctrl+c"})
	send("\x1b")
	expect(Key{Name: "esc"})
	send("\x1b[200~x\r")
	time.Sleep(80 * time.Millisecond) // pastes may arrive slowly
	send("\ny\x1b[201~z")
	expect(Key{Name: "paste", Text: "x\ny"}, Key{Text: "z"})
}

func TestEditor(t *testing.T) {
	e := NewEditor()
	press := func(names ...string) {
		for _, n := range names {
			e.Handle(Key{Name: n})
		}
	}
	e.Insert("한글 test")
	if rows, r, c := e.View(6); len(rows) != 2 || r != 1 || c != 3 {
		t.Errorf("%q %d %d", rows, r, c)
	}
	e.View(40)
	press("ctrl+w", "backspace", "backspace")
	e.Insert("\nx")
	press("up", "end")
	e.Insert("!")
	if e.String() != "한!\nx" {
		t.Errorf("%q", e.String())
	}
	e.Remember("old")
	e.Set("draft")
	press("up")
	if e.String() != "old" {
		t.Errorf("%q", e.String())
	}
	press("down")
	if e.String() != "draft" {
		t.Errorf("%q", e.String())
	}
	e.Set("\u1112\u1161\u11ab") // decomposed syllable deletes as a unit
	press("backspace")
	if e.String() != "" {
		t.Errorf("%q", e.String())
	}
}

func TestMarkdownFence(t *testing.T) {
	var m Markdown
	var out []string
	for _, l := range []string{"````go", "```", "**x**", "````", "a **b** `c**d**`"} {
		out = append(out, m.Line(l))
	}
	if out[2] != Cyan+"**x**"+Reset || out[4] != "a "+Bold+"b"+Reset+" "+Cyan+"c**d**"+Reset {
		t.Errorf("%q", strings.Join(out, "\n"))
	}
}
