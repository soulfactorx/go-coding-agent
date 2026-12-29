package tools

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxMatches = 200

// Files lists files under root as slash-separated relative paths, honouring
// .gitignore through git when root is inside a repository.
func Files(ctx context.Context, root string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = root
	if out, err := cmd.Output(); err == nil {
		var files []string
		for _, f := range strings.Split(string(out), "\x00") {
			if f == "" {
				continue
			}
			if _, err := os.Lstat(filepath.Join(root, f)); err == nil { // skip deleted
				files = append(files, f)
			}
		}
		return files, nil
	}
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if p == root {
				return err
			}
			return nil // unreadable entries are skipped
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (n == ".git" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// matchGlob matches name against pattern. Patterns without a slash match the
// base name; ** matches any number of directories.
func matchGlob(pattern, name string) (bool, error) {
	if !strings.Contains(pattern, "/") {
		return path.Match(pattern, path.Base(name))
	}
	return matchParts(strings.Split(strings.TrimPrefix(pattern, "./"), "/"), strings.Split(name, "/"))
}

func matchParts(pat, name []string) (bool, error) {
	if len(pat) == 0 {
		return len(name) == 0, nil
	}
	if pat[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if m, err := matchParts(pat[1:], name[i:]); m || err != nil {
				return m, err
			}
		}
		return false, nil
	}
	if len(name) == 0 {
		return false, nil
	}
	m, err := path.Match(pat[0], name[0])
	if !m || err != nil {
		return false, err
	}
	return matchParts(pat[1:], name[1:])
}

func grepTool(cwd string) Tool {
	type args struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignoreCase"`
	}
	return define("grep",
		"Search file contents with a regular expression (RE2). Respects .gitignore. Returns path:line:text, at most 200 matches.",
		`{"type":"object","properties":{
			"pattern":{"type":"string","description":"Regular expression"},
			"path":{"type":"string","description":"File or directory to search (default: working directory)"},
			"glob":{"type":"string","description":"Only search files matching this glob, e.g. *.go or cmd/**/*.go"},
			"ignoreCase":{"type":"boolean"}
		},"required":["pattern"]}`,
		func(ctx context.Context, a args, _ func(string)) Result {
			expr := a.Pattern
			if a.IgnoreCase {
				expr = "(?i)" + expr
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				return fail("%v", err)
			}
			root := resolve(cwd, a.Path)
			st, err := os.Stat(root)
			if err != nil {
				return fail("%v", err)
			}
			files := []string{filepath.Base(root)}
			if st.IsDir() {
				if files, err = Files(ctx, root); err != nil {
					return fail("%v", err)
				}
			} else {
				root = filepath.Dir(root)
			}
			var out []string
			for _, f := range files {
				if ctx.Err() != nil {
					return fail("[Aborted by the user]")
				}
				if a.Glob != "" {
					m, err := matchGlob(a.Glob, f)
					if err != nil {
						return fail("%v", err)
					}
					if !m {
						continue
					}
				}
				full := filepath.Join(root, f)
				if st, err := os.Stat(full); err != nil || !st.Mode().IsRegular() {
					continue
				}
				data, err := os.ReadFile(full)
				if err != nil || bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
					continue
				}
				for i, line := range splitLines(string(data)) {
					line = strings.TrimRight(line, "\r\n")
					if !re.MatchString(line) {
						continue
					}
					if len(out) == maxMatches {
						return ok(strings.Join(out, "\n") + fmt.Sprintf("\n\n[Stopped at %d matches; narrow the search.]", maxMatches))
					}
					if len(line) > 250 {
						line = line[:250] + "..."
					}
					out = append(out, validUTF8(fmt.Sprintf("%s:%d:%s", relTo(cwd, full), i+1, line)))
				}
			}
			if len(out) == 0 {
				return ok("No matches")
			}
			return ok(strings.Join(out, "\n"))
		})
}

func findTool(cwd string) Tool {
	type args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
	}
	return define("find",
		"Find files by glob. Respects .gitignore. A pattern without a slash matches file names at any depth; ** spans directories.",
		`{"type":"object","properties":{
			"pattern":{"type":"string","description":"Glob, e.g. *_test.go or cmd/**/*.go"},
			"path":{"type":"string","description":"Directory to search (default: working directory)"}
		},"required":["pattern"]}`,
		func(ctx context.Context, a args, _ func(string)) Result {
			root := resolve(cwd, a.Path)
			files, err := Files(ctx, root)
			if err != nil {
				return fail("%v", err)
			}
			var out []string
			for _, f := range files {
				m, err := matchGlob(a.Pattern, f)
				if err != nil {
					return fail("%v", err)
				}
				if m {
					out = append(out, relTo(cwd, filepath.Join(root, f)))
				}
			}
			if len(out) == 0 {
				return ok("No files found")
			}
			sort.Strings(out)
			return list(out)
		})
}

func lsTool(cwd string) Tool {
	type args struct {
		Path string `json:"path"`
	}
	return define("ls",
		"List a directory. Directories end with a slash.",
		`{"type":"object","properties":{"path":{"type":"string","description":"Directory (default: working directory)"}}}`,
		func(_ context.Context, a args, _ func(string)) Result {
			entries, err := os.ReadDir(resolve(cwd, a.Path))
			if err != nil {
				return fail("%v", err)
			}
			var out []string
			for _, e := range entries {
				n := e.Name()
				if e.IsDir() {
					n += "/"
				}
				out = append(out, n)
			}
			if len(out) == 0 {
				return ok("(empty directory)")
			}
			return list(out)
		})
}

func list(items []string) Result {
	text, kept, total := head(validUTF8(strings.Join(items, "\n")))
	if kept < total {
		text += fmt.Sprintf("\n[%d of %d entries shown; narrow the search.]", kept, total)
	}
	return ok(text)
}

func relTo(cwd, p string) string {
	if r, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}
