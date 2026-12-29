package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func run(t *testing.T, dir, name string, args map[string]any) Result {
	t.Helper()
	in, _ := json.Marshal(args)
	return Builtin(dir)[name].Run(context.Background(), in, func(string) {})
}

func put(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRead(t *testing.T) {
	d := t.TempDir()
	var b strings.Builder
	for i := 1; i <= 2500; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	put(t, d, "big", b.String())
	if s := run(t, d, "read", map[string]any{"path": "big"}).Text(); !strings.Contains(s, "line 2000\n\n[Lines 1-2000 of 2500. Continue with offset=2001.]") {
		t.Error(s[len(s)-100:])
	}
	if s := run(t, d, "read", map[string]any{"path": "big", "offset": 2499}).Text(); s != "line 2499\nline 2500\n" {
		t.Errorf("%q", s)
	}
	put(t, d, "bin", "a\x00b")
	put(t, d, "long", strings.Repeat("x", 60<<10))
	put(t, d, "img", "\x89PNG\r\n\x1a\nrest")
	for path, isErr := range map[string]bool{"bin": true, "long": true, "none": true, ".": true, "img": false} {
		if r := run(t, d, "read", map[string]any{"path": path}); r.IsError != isErr {
			t.Errorf("%s: %+v", path, r)
		}
	}
	if r := run(t, d, "read", map[string]any{}); !r.IsError || !strings.Contains(r.Text(), "path") {
		t.Error("missing argument accepted")
	}
	if r := run(t, d, "read", map[string]any{"path": 3}); !r.IsError {
		t.Error("wrong type accepted")
	}
}

func TestEdit(t *testing.T) {
	d := t.TempDir()
	for name, c := range map[string]struct{ before, old, new, after string }{
		"simple":    {"a\nb\nc\n", "b", "$1", "a\n$1\nc\n"},
		"crlf":      {"a\r\nb\r\nc\n", "a\nb", "x\ny", "x\r\ny\r\nc\n"},
		"ambiguous": {"b b", "b", "c", ""},
		"missing":   {"a", "b", "c", ""},
		"no change": {"a", "a", "a", ""},
		"empty old": {"a", "", "c", ""},
	} {
		p := put(t, d, "f", c.before)
		r := run(t, d, "edit", map[string]any{"path": "f", "oldText": c.old, "newText": c.new})
		want := c.after
		if want == "" {
			want = c.before
		}
		if got, _ := os.ReadFile(p); string(got) != want || r.IsError != (c.after == "") {
			t.Errorf("%s: file %q, result %+v", name, got, r)
		}
	}
	put(t, d, "f", "one\ntwo\nthree\n")
	if r := run(t, d, "edit", map[string]any{"path": "f", "oldText": "one\ntwo", "newText": "one\n2"}); r.Display != "-   2 two\n+   2 2" {
		t.Errorf("%q", r.Display)
	}
}

func TestWriteCreatesDirectories(t *testing.T) {
	d := t.TempDir()
	run(t, d, "write", map[string]any{"path": "a/b/c", "content": "x"})
	if got, _ := os.ReadFile(filepath.Join(d, "a/b/c")); string(got) != "x" {
		t.Errorf("%q", got)
	}
}

func TestBash(t *testing.T) {
	d := t.TempDir()
	r := run(t, d, "bash", map[string]any{"command": "echo out; echo err >&2; exit 3"})
	if !r.IsError || r.Text() != "out\nerr\n\n[Exit code 3]" {
		t.Errorf("%q", r.Text())
	}
	// Truncation keeps the tail, and the spill file has everything.
	r = run(t, d, "bash", map[string]any{"command": "seq 1 100000"})
	m := regexp.MustCompile(`Full output: (\S+)\]`).FindStringSubmatch(r.Text())
	if m == nil || !strings.HasSuffix(r.Text(), "\n100000\n") || len(r.Text()) > maxBytes+300 {
		t.Fatalf("unexpected truncation, %d bytes", len(r.Text()))
	}
	defer os.Remove(m[1])
	if full, _ := os.ReadFile(m[1]); strings.Count(string(full), "\n") != 100000 || !strings.HasPrefix(string(full), "1\n2\n") {
		t.Error("incomplete spill file")
	}
}

func TestBashStopsTheWholeProcessGroup(t *testing.T) {
	d := t.TempDir()
	start := time.Now()
	r := run(t, d, "bash", map[string]any{"command": "(sleep 1; touch leaked) & sleep 30", "timeout": 0.2})
	if !r.IsError || !strings.Contains(r.Text(), "Timed out") || time.Since(start) > 3*time.Second {
		t.Errorf("%q after %s", r.Text(), time.Since(start))
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(d, "leaked")); err == nil {
		t.Error("child survived")
	}
	// A background child must not block the call.
	start = time.Now()
	if r := run(t, d, "bash", map[string]any{"command": "sleep 5 & echo hi"}); r.IsError || r.Text() != "hi\n" || time.Since(start) > 3*time.Second {
		t.Errorf("%q after %s", r.Text(), time.Since(start))
	}
}

func TestSearch(t *testing.T) {
	d := t.TempDir()
	put(t, d, "main.go", "package main\n// TODO x\n")
	put(t, d, "sub/deep/a_test.go", "// todo y\n")
	put(t, d, "sub/readme.md", "TODO\n")
	if s := run(t, d, "grep", map[string]any{"pattern": "todo", "ignoreCase": true, "glob": "*.go"}).Text(); s != "main.go:2:// TODO x\nsub/deep/a_test.go:1:// todo y" {
		t.Errorf("%q", s)
	}
	if s := run(t, d, "grep", map[string]any{"pattern": "TODO", "path": "main.go"}).Text(); s != "main.go:2:// TODO x" {
		t.Errorf("%q", s)
	}
	if s := run(t, d, "find", map[string]any{"pattern": "sub/**/*.go"}).Text(); s != "sub/deep/a_test.go" {
		t.Errorf("%q", s)
	}
	if s := run(t, d, "ls", map[string]any{}).Text(); s != "main.go\nsub/" {
		t.Errorf("%q", s)
	}
}

func TestExternal(t *testing.T) {
	d := t.TempDir()
	p := put(t, d, "tool.sh", `#!/bin/sh
if [ "$1" = --describe ]; then
  echo '{"name":"echo","description":"d","input_schema":{"type":"object"}}'; exit
fi
cat; exit 4
`)
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	tool, err := External(context.Background(), d, p)
	if err != nil {
		t.Fatal(err)
	}
	r := tool.Run(context.Background(), json.RawMessage(`{"a":1}`), nil)
	if tool.Name != "echo" || !r.IsError || !strings.HasPrefix(r.Text(), `{"a":1}`) {
		t.Errorf("%+v", r)
	}
	if _, err := External(context.Background(), d, "/bin/echo"); err == nil {
		t.Error("accepted a program without a description")
	}
}
