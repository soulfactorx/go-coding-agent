package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResources(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	dir, cwd := filepath.Join(home, ".gca"), filepath.Join(root, "p", "sub")
	put(t, filepath.Join(dir, "AGENTS.md"), "global")
	put(t, filepath.Join(root, "p", "CLAUDE.md"), "parent")
	put(t, filepath.Join(cwd, "AGENTS.md"), "near")
	put(t, filepath.Join(cwd, "CLAUDE.md"), "shadowed")
	put(t, filepath.Join(dir, "skills", "x", "SKILL.md"), "---\nname: x\ndescription: >\n  folded\n  text\n---\nbody\n")
	put(t, filepath.Join(cwd, ".gca", "prompts", "review.md"), "---\ndescription: d\n---\nReview $1 with $@")

	p := SystemPrompt(PromptInput{Cwd: cwd, Tools: []string{"read", "bash"}, Context: ContextFiles(dir, cwd), Skills: Skills(dir, cwd)})
	g, a, n := strings.Index(p, "global"), strings.Index(p, "\nparent"), strings.Index(p, "\nnear")
	if g < 0 || a < g || n < a || strings.Contains(p, "shadowed") {
		t.Errorf("context order wrong:\n%s", p)
	}
	if !strings.Contains(p, "- x: folded text (") || strings.Contains(p, "body") {
		t.Errorf("skill listing wrong:\n%s", p)
	}
	if ps := Prompts(dir, cwd); len(ps) != 1 || ps[0].Expand("a b") != "Review a with a b" {
		t.Errorf("%+v", ps)
	}
	if got := (Prompt{Text: "Do it"}).Expand("now"); got != "Do it\n\nnow" {
		t.Errorf("%q", got)
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "settings.json"), `{"providers":{"local":{"api":"openai","baseUrl":"http://x/v1","models":[{"id":"org/m","contextWindow":8000}]}}}`)
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "k")
	t.Setenv("OPENAI_API_KEY", "")
	if p, m, err := s.Resolve("", ""); err != nil || p.Name() != "anthropic" || !m.Thinking {
		t.Errorf("default: %v %v %v", p, m, err)
	}
	if p, m, err := s.Resolve("", "local/org/m"); err != nil || p.Name() != "local" || m.ContextWindow != 8000 {
		t.Errorf("local: %v %v %v", p, m, err)
	}
	for _, c := range [][2]string{{"", "openai/x"}, {"nope", ""}, {"ollama", ""}} {
		if _, _, err := s.Resolve(c[0], c[1]); err == nil {
			t.Errorf("%v resolved", c)
		}
	}
}
