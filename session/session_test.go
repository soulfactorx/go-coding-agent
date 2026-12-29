package session

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/soulfactorx/go-coding-agent/llm"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func answer(s string) llm.Message {
	return llm.Message{Role: llm.Assistant, Content: []llm.Block{{Type: llm.BlockThinking, Signature: "s"}, llm.Text(s)}}
}

func TestRoundTripBranchAndList(t *testing.T) {
	dir := t.TempDir()
	s := New(dir, "/w")
	must(t, s.AppendSystem("sys", "h"))
	if _, err := os.Stat(s.Path); err == nil {
		t.Error("unused session was written")
	}
	must(t, s.AppendMessage(llm.UserText("first")))
	fork := s.Leaf
	must(t, s.AppendMessage(answer("A")))
	s.Leaf = fork
	must(t, s.AppendMessage(answer("B")))
	must(t, s.SetName("my name"))

	r, err := Open(s.Path)
	must(t, err)
	c := r.Context()
	if c.System != "sys" || len(c.Messages) != 2 || c.Messages[1].PlainText() != "B" || !llm.HasThinking(c.Messages) {
		t.Errorf("%+v", c)
	}
	r.Leaf = r.Entries[2].ID
	if got := r.Context().Messages[1].PlainText(); got != "A" {
		t.Errorf("other branch is %q", got)
	}
	l, err := List(dir, "/w")
	must(t, err)
	if len(l) != 1 || l[0].Title != "my name" {
		t.Errorf("%+v", l)
	}
	if st, _ := os.Stat(s.Path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
}

func TestSystemChangeDropsThinkingAndCompactionReplaces(t *testing.T) {
	s := New("", "/w")
	must(t, s.AppendSystem("one", "h"))
	must(t, s.AppendMessage(llm.UserText("q")))
	must(t, s.AppendMessage(answer("a")))
	must(t, s.AppendSystem("two", "h2"))
	if c := s.Context(); c.System != "two" || llm.HasThinking(c.Messages) || len(c.Messages) != 2 {
		t.Errorf("%+v", c)
	}
	must(t, s.AppendCompaction("sum", 10))
	must(t, s.AppendMessage(llm.UserText("next")))
	if c := s.Context(); len(c.Messages) != 2 || c.System != "two" {
		t.Errorf("%+v", c)
	}
}

func TestCrashRecovery(t *testing.T) {
	s := New(t.TempDir(), "/w")
	must(t, s.AppendMessage(llm.UserText("q")))
	must(t, s.AppendMessage(llm.Message{Role: llm.Assistant, Content: []llm.Block{
		{Type: llm.BlockToolUse, ID: "t", Name: "bash", Input: json.RawMessage("{}")}}}))
	f, err := os.OpenFile(s.Path, os.O_APPEND|os.O_WRONLY, 0)
	must(t, err)
	_, _ = f.WriteString(`{"type":"mess`)
	must(t, f.Close())

	r, err := Open(s.Path)
	must(t, err)
	if m := r.Context().Messages; r.Skipped != 1 || len(m) != 3 || m[2].Content[0].ToolUseID != "t" {
		t.Errorf("skipped %d, %+v", r.Skipped, m)
	}
	must(t, r.AppendMessage(llm.UserText("again")))
	r, err = Open(s.Path)
	must(t, err)
	if m := r.Context().Messages; len(m) != 4 || m[3].PlainText() != "again" {
		t.Errorf("%+v", m)
	}
}
