package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
)

// ContextFile is an AGENTS.md or CLAUDE.md that applies to the project.
type ContextFile struct{ Path, Text string }

// ContextFiles collects instructions: the global file first, then one per
// directory from the filesystem root down to cwd, so the closest comes last.
func ContextFiles(dir, cwd string) []ContextFile {
	var dirs []string
	for d := cwd; ; d = filepath.Dir(d) {
		dirs = append([]string{d}, dirs...)
		if d == filepath.Dir(d) {
			break
		}
	}
	var out []ContextFile
	seen := map[string]bool{}
	for _, d := range append([]string{dir}, dirs...) {
		if seen[d] {
			continue
		}
		seen[d] = true
		for _, n := range []string{"AGENTS.md", "CLAUDE.md"} {
			p := filepath.Join(d, n)
			if data, err := os.ReadFile(p); err == nil {
				if t := strings.TrimSpace(string(data)); t != "" {
					out = append(out, ContextFile{p, t})
				}
				break
			}
		}
	}
	return out
}

// Skill is a capability described by a SKILL.md file. Only its name and
// description enter the prompt; the model reads the rest when it needs it.
type Skill struct{ Name, Description, Path string }

// Skills finds skills in the user's and the project's directories. The
// project's version wins when names collide.
func Skills(dir, cwd string) []Skill {
	byName := map[string]Skill{}
	roots := []string{filepath.Join(dir, "skills")}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, ".agents", "skills"))
	}
	roots = append(roots, filepath.Join(cwd, ".agents", "skills"), filepath.Join(cwd, ".gca", "skills"))
	for _, root := range roots {
		paths, _ := filepath.Glob(filepath.Join(root, "*", "SKILL.md"))
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			meta, _ := frontmatter(string(data))
			s := Skill{Name: meta["name"], Description: meta["description"], Path: p}
			if s.Name == "" {
				s.Name = filepath.Base(filepath.Dir(p))
			}
			if s.Description != "" {
				byName[s.Name] = s
			}
		}
	}
	out := make([]Skill, 0, len(byName))
	for _, s := range byName {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// frontmatter splits "---" delimited metadata from the body. It understands
// the subset of YAML that skills use: one-line scalars, quoted or not, and
// block scalars.
func frontmatter(s string) (map[string]string, string) {
	meta := map[string]string{}
	s = strings.ReplaceAll(strings.TrimPrefix(s, "\ufeff"), "\r\n", "\n")
	if !strings.HasPrefix(s, "---\n") {
		return meta, s
	}
	head, body, found := strings.Cut(s[4:], "\n---")
	if !found {
		return meta, s
	}
	if i := strings.IndexByte(body, '\n'); i >= 0 {
		body = body[i+1:]
	} else {
		body = ""
	}
	key := ""
	for _, line := range strings.Split(head, "\n") {
		if key != "" && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			meta[key] = strings.TrimSpace(meta[key] + " " + strings.TrimSpace(line))
			continue
		}
		k, v, found := strings.Cut(line, ":")
		if !found {
			key = ""
			continue
		}
		key, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case v == ">" || v == "|" || v == ">-" || v == "|-":
			v = ""
		case len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0]:
			v = v[1 : len(v)-1]
		}
		meta[key] = v
	}
	return meta, body
}

// SkillPrompt is the message sent when the user invokes a skill directly.
func SkillPrompt(s Skill, args string) (string, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil {
		return "", err
	}
	_, body := frontmatter(string(data))
	p := fmt.Sprintf("Use the skill below. Paths in it are relative to %s.\n\n<skill name=%q>\n%s\n</skill>",
		filepath.Dir(s.Path), s.Name, strings.TrimSpace(body))
	if args != "" {
		p += "\n\n" + args
	}
	return p, nil
}

// Prompt is a reusable prompt, invoked as /name.
type Prompt struct{ Name, Description, Text string }

// Prompts finds prompt templates in the user's and the project's directories.
func Prompts(dir, cwd string) []Prompt {
	byName := map[string]Prompt{}
	for _, root := range []string{filepath.Join(dir, "prompts"), filepath.Join(cwd, ".gca", "prompts")} {
		paths, _ := filepath.Glob(filepath.Join(root, "*.md"))
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			meta, body := frontmatter(string(data))
			n := strings.TrimSuffix(filepath.Base(p), ".md")
			byName[n] = Prompt{Name: n, Description: meta["description"], Text: strings.TrimSpace(body)}
		}
	}
	out := make([]Prompt, 0, len(byName))
	for _, p := range byName {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var placeholder = regexp.MustCompile(`\$(@|ARGUMENTS|[1-9])`)

// Expand fills in $1 to $9 and $@ (or $ARGUMENTS). Arguments are appended when
// the template has no placeholder for them.
func (p Prompt) Expand(args string) string {
	args = strings.TrimSpace(args)
	if !placeholder.MatchString(p.Text) {
		return strings.TrimSpace(p.Text + "\n\n" + args)
	}
	words := strings.Fields(args)
	return placeholder.ReplaceAllStringFunc(p.Text, func(m string) string {
		if m == "$@" || m == "$ARGUMENTS" {
			return args
		}
		if i := int(m[1] - '1'); i < len(words) {
			return words[i]
		}
		return ""
	})
}

// PromptInput is everything the system prompt is made from.
type PromptInput struct {
	Cwd      string
	Tools    []string
	Context  []ContextFile
	Skills   []Skill
	Override string // replaces the base prompt
	Append   string
}

const basePrompt = `You are an expert coding assistant. You help the user by reading files, running commands, editing code and writing new files.

Guidelines:
`

// SystemPrompt builds the system prompt. It is short on purpose, and everything
// in it is visible with "gca --show-system-prompt".
func SystemPrompt(in PromptInput) string {
	has := map[string]bool{}
	for _, t := range in.Tools {
		has[t] = true
	}
	var b strings.Builder
	if in.Override != "" {
		b.WriteString(strings.TrimSpace(in.Override) + "\n")
	} else {
		b.WriteString(basePrompt)
		rule := func(when bool, s string) {
			if when {
				b.WriteString("- " + s + "\n")
			}
		}
		rule(has["bash"] && !has["grep"], "Use bash for searching and listing files (rg, grep, find, ls)")
		rule(has["read"] && has["edit"], "Read a file before you edit it, with read rather than cat or sed")
		rule(has["edit"] && has["write"], "Use edit for precise changes, and write only for new files or complete rewrites")
		rule(!has["bash"] && !has["edit"] && !has["write"], "You cannot change anything in this session; explore, explain and plan")
		rule(true, "Be concise, and show file paths clearly")
	}
	if a := strings.TrimSpace(in.Append); a != "" {
		b.WriteString("\n" + a + "\n")
	}
	if len(in.Context) > 0 {
		b.WriteString("\n# Project instructions\n")
		for _, c := range in.Context {
			fmt.Fprintf(&b, "\n## %s\n\n%s\n", c.Path, c.Text)
		}
	}
	if len(in.Skills) > 0 && (has["read"] || has["bash"]) {
		b.WriteString("\n# Skills\n\nWhen a task matches a description below, read that skill file first and follow it.\n\n")
		for _, s := range in.Skills {
			fmt.Fprintf(&b, "- %s: %s (%s)\n", s.Name, s.Description, s.Path)
		}
	}
	fmt.Fprintf(&b, "\nWorking directory: %s\nPlatform: %s\nSession started: %s\n", in.Cwd, runtime.GOOS, time.Now().Format("2006-01-02"))
	return b.String()
}
