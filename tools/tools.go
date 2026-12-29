// Package tools implements the agent's built-in tools. The default set is
// deliberately four tools: read, bash, edit and write. grep, find and ls exist
// for read-only setups where bash is switched off.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/soulfactorx/go-coding-agent/llm"
)

const (
	maxLines = 2000
	maxBytes = 50 * 1024
)

// Result separates what the model sees (Content) from what a person sees
// (Display, when it differs).
type Result struct {
	Content []llm.Block
	Display string
	IsError bool
}

// Tool is one capability offered to the model.
type Tool struct {
	llm.ToolSpec
	// Run executes the tool. update may be called with partial output.
	Run func(ctx context.Context, input json.RawMessage, update func(string)) Result
}

func ok(s string) Result { return Result{Content: []llm.Block{llm.Text(s)}} }

func fail(format string, args ...any) Result {
	return Result{Content: []llm.Block{llm.Text(fmt.Sprintf(format, args...))}, IsError: true}
}

// Text returns the textual part of the result.
func (r Result) Text() string {
	return llm.Message{Content: r.Content}.PlainText()
}

// DefaultNames is the tool set used unless the user asks for another.
var DefaultNames = []string{"read", "bash", "edit", "write"}

// Builtin returns every built-in tool, keyed by name, working relative to cwd.
func Builtin(cwd string) map[string]Tool {
	m := map[string]Tool{}
	for _, t := range []Tool{readTool(cwd), bashTool(cwd), editTool(cwd), writeTool(cwd), grepTool(cwd), findTool(cwd), lsTool(cwd)} {
		m[t.Name] = t
	}
	return m
}

// define builds a tool whose arguments decode into T after checking that every
// required property is present.
func define[T any](name, desc, schema string, run func(context.Context, T, func(string)) Result) Tool {
	var parsed struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal([]byte(schema), &parsed); err != nil {
		panic("tool " + name + ": " + err.Error())
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, []byte(schema))
	return Tool{
		ToolSpec: llm.ToolSpec{Name: name, Description: desc, Schema: compact.Bytes()},
		Run: func(ctx context.Context, input json.RawMessage, update func(string)) Result {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(input, &fields); err != nil {
				return fail("Invalid arguments: %v", err)
			}
			for _, r := range parsed.Required {
				if v, present := fields[r]; !present || string(v) == "null" {
					return fail("Invalid arguments: missing required property %q", r)
				}
			}
			var args T
			if err := json.Unmarshal(input, &args); err != nil {
				return fail("Invalid arguments: %v", err)
			}
			return run(ctx, args, update)
		},
	}
}

func resolve(cwd, p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// head keeps the first lines of s within the output limits and reports how
// many complete lines were kept out of the total.
func head(s string) (out string, kept, total int) {
	lines := splitLines(s)
	size := 0
	for i, l := range lines {
		if i == maxLines || size+len(l) > maxBytes {
			return strings.Join(lines[:i], ""), i, len(lines)
		}
		size += len(l)
	}
	return s, len(lines), len(lines)
}

// splitLines splits after each newline without inventing a trailing line.
func splitLines(s string) []string {
	l := strings.SplitAfter(s, "\n")
	if n := len(l); l[n-1] == "" {
		l = l[:n-1]
	}
	return l
}

func validUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}
