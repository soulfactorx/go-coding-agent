package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/soulfactorx/go-coding-agent/llm"
)

// maxImage is the largest image file sent to the model; base64 adds a third.
const maxImage = 3_700_000

func readTool(cwd string) Tool {
	type args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	return define("read",
		"Read a file. Text output is limited to 2000 lines or 50KB; use offset and limit to page through larger files. Images (png, jpg, gif, webp) are returned as images.",
		`{"type":"object","properties":{
			"path":{"type":"string","description":"File path, relative or absolute"},
			"offset":{"type":"integer","description":"First line to read, starting at 1"},
			"limit":{"type":"integer","description":"Maximum number of lines"}
		},"required":["path"]}`,
		func(_ context.Context, a args, _ func(string)) Result {
			p := resolve(cwd, a.Path)
			st, err := os.Stat(p)
			if err != nil {
				return fail("%v", err)
			}
			if st.IsDir() {
				return fail("%s is a directory", a.Path)
			}
			if !st.Mode().IsRegular() {
				return fail("%s is not a regular file", a.Path)
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return fail("%v", err)
			}
			if img, is, err := ImageBlock(data); is {
				if err != nil {
					return fail("%s: %v", a.Path, err)
				}
				return Result{Content: []llm.Block{llm.Text("Image " + a.Path), img},
					Display: fmt.Sprintf("[image, %d bytes]", len(data))}
			}
			if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
				return fail("%s is a binary file (%d bytes)", a.Path, len(data))
			}
			if len(data) == 0 {
				return ok("(empty file)")
			}
			lines := splitLines(validUTF8(string(data)))
			start := max(a.Offset, 1)
			if start > len(lines) {
				return fail("offset %d is past the end of the file (%d lines)", start, len(lines))
			}
			end := len(lines)
			if a.Limit > 0 {
				end = min(end, start-1+a.Limit)
			}
			text, kept, _ := head(strings.Join(lines[start-1:end], ""))
			if kept == 0 {
				return fail("line %d alone is %d bytes, over the 50KB limit; use bash to read part of it", start, len(lines[start-1]))
			}
			if last := start - 1 + kept; last < len(lines) {
				text = strings.TrimRight(text, "\n") + fmt.Sprintf("\n\n[Lines %d-%d of %d. Continue with offset=%d.]", start, last, len(lines), last+1)
			}
			return ok(text)
		})
}

// ImageBlock turns image bytes into a block. is reports whether data is an
// image at all; err is set for images that cannot be sent.
func ImageBlock(data []byte) (b llm.Block, is bool, err error) {
	switch mt := http.DetectContentType(data); mt {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		if len(data) > maxImage {
			return b, true, fmt.Errorf("image is %d bytes, over the %d byte limit; resize it first", len(data), maxImage)
		}
		return llm.Block{Type: llm.BlockImage, MediaType: mt, Data: base64.StdEncoding.EncodeToString(data)}, true, nil
	}
	return b, false, nil
}

func writeTool(cwd string) Tool {
	type args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	return define("write",
		"Write a file, creating parent directories and overwriting any existing content.",
		`{"type":"object","properties":{
			"path":{"type":"string","description":"File path, relative or absolute"},
			"content":{"type":"string","description":"Complete file content"}
		},"required":["path","content"]}`,
		func(_ context.Context, a args, _ func(string)) Result {
			p := resolve(cwd, a.Path)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return fail("%v", err)
			}
			if err := os.WriteFile(p, []byte(a.Content), 0o644); err != nil {
				return fail("%v", err)
			}
			return ok(fmt.Sprintf("Wrote %d bytes to %s", len(a.Content), a.Path))
		})
}

func editTool(cwd string) Tool {
	type args struct {
		Path    string `json:"path"`
		OldText string `json:"oldText"`
		NewText string `json:"newText"`
	}
	return define("edit",
		"Replace one exact occurrence of oldText in a file with newText. oldText must match exactly, including whitespace, and must be unique in the file.",
		`{"type":"object","properties":{
			"path":{"type":"string","description":"File path, relative or absolute"},
			"oldText":{"type":"string","description":"Exact text to replace"},
			"newText":{"type":"string","description":"Replacement text"}
		},"required":["path","oldText","newText"]}`,
		func(_ context.Context, a args, _ func(string)) Result {
			if a.OldText == "" {
				return fail("oldText is empty; use write to create a file")
			}
			p := resolve(cwd, a.Path)
			data, err := os.ReadFile(p)
			if err != nil {
				return fail("%v", err)
			}
			s, old, repl := string(data), a.OldText, a.NewText
			n := strings.Count(s, old)
			if n == 0 && strings.Contains(s, "\r\n") {
				// The model sees and writes \n; match and keep the file's CRLF.
				crlf := func(t string) string {
					return strings.ReplaceAll(strings.ReplaceAll(t, "\r\n", "\n"), "\n", "\r\n")
				}
				old, repl = crlf(old), crlf(repl)
				n = strings.Count(s, old)
			}
			switch {
			case n == 0:
				return fail("oldText was not found in %s. It must match exactly, including whitespace; read the file again.", a.Path)
			case n > 1:
				return fail("oldText occurs %d times in %s. Include more surrounding text to make it unique.", n, a.Path)
			case old == repl:
				return fail("oldText and newText are identical; nothing to change")
			}
			at := strings.Index(s, old)
			if err := os.WriteFile(p, []byte(s[:at]+repl+s[at+len(old):]), 0o644); err != nil {
				return fail("%v", err)
			}
			r := ok("Edited " + a.Path)
			r.Display = diff(s, at, old, repl)
			return r
		})
}

// diff renders a single replacement at byte offset at of s as changed lines.
func diff(s string, at int, old, repl string) string {
	start := strings.LastIndexByte(s[:at], '\n') + 1
	end := len(s)
	if i := strings.IndexByte(s[at+len(old):], '\n'); i >= 0 {
		end = at + len(old) + i
	}
	before := strings.Split(s[start:end], "\n")
	after := strings.Split(s[start:at]+repl+s[at+len(old):end], "\n")
	line := strings.Count(s[:start], "\n") + 1
	for len(before) > 0 && len(after) > 0 && before[0] == after[0] {
		before, after, line = before[1:], after[1:], line+1
	}
	for len(before) > 0 && len(after) > 0 && before[len(before)-1] == after[len(after)-1] {
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	var b strings.Builder
	for i, l := range before {
		fmt.Fprintf(&b, "-%4d %s\n", line+i, strings.TrimSuffix(l, "\r"))
	}
	for i, l := range after {
		fmt.Fprintf(&b, "+%4d %s\n", line+i, strings.TrimSuffix(l, "\r"))
	}
	return strings.TrimSuffix(b.String(), "\n")
}
