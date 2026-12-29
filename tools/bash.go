package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

func bashTool(cwd string) Tool {
	type args struct {
		Command string  `json:"command"`
		Timeout float64 `json:"timeout"`
	}
	return define("bash",
		"Run a bash command in the working directory and return stdout and stderr combined. Output is limited to the last 2000 lines or 50KB; when truncated, the full output is saved to a file. Runs in the foreground with no stdin and no default timeout.",
		`{"type":"object","properties":{
			"command":{"type":"string","description":"Command to run"},
			"timeout":{"type":"number","description":"Timeout in seconds (optional)"}
		},"required":["command"]}`,
		func(ctx context.Context, a args, update func(string)) Result {
			return Shell(ctx, cwd, a.Command, time.Duration(a.Timeout*float64(time.Second)), update)
		})
}

// Shell runs command with bash (or sh) and waits for it. Cancelling ctx or
// reaching the timeout kills the whole process group.
func Shell(ctx context.Context, cwd, command string, timeout time.Duration, update func(string)) Result {
	run := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		run, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		if shell, err = exec.LookPath("sh"); err != nil {
			return fail("no bash or sh found in PATH")
		}
	}
	cmd := exec.CommandContext(run, shell, "-c", command)
	cmd.Dir = cwd
	killGroup(cmd)
	// A background child may keep the pipe open after the shell exits.
	cmd.WaitDelay = 500 * time.Millisecond
	out := &capture{update: update}
	cmd.Stdout, cmd.Stderr = out, out
	err = cmd.Run()
	text := out.finish()

	status := ""
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		status = "[Aborted by the user]"
	case run.Err() != nil:
		status = fmt.Sprintf("[Timed out after %s]", timeout)
	case errors.As(err, &exit):
		status = fmt.Sprintf("[Exit code %d]", exit.ExitCode())
		if exit.ExitCode() < 0 {
			status = "[" + exit.Error() + "]"
		}
	case err != nil && !errors.Is(err, exec.ErrWaitDelay):
		status = "[" + err.Error() + "]"
	}
	if status == "" {
		if text == "" {
			text = "(no output)"
		}
		return ok(text)
	}
	if text != "" {
		text = strings.TrimRight(text, "\n") + "\n\n"
	}
	r := ok(text + status)
	r.IsError = true
	return r
}

// capture keeps the tail of a command's output in memory and spills
// everything to a temporary file once it exceeds the limit.
type capture struct {
	mu     sync.Mutex
	update func(string)
	tail   []byte
	total  int
	lines  int
	file   *os.File
	failed bool
	shown  time.Time // last update
}

func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.total += len(p)
	c.lines += bytes.Count(p, []byte("\n"))
	c.tail = append(c.tail, p...)
	if c.file != nil {
		if _, err := c.file.Write(p); err != nil {
			c.failed = true
		}
	} else if !c.failed && (c.total > maxBytes || c.lines > maxLines) {
		// tail still holds everything written so far.
		f, err := os.CreateTemp("", "gca-output-*.log")
		if err != nil {
			c.failed = true
		} else {
			c.file = f
			if _, err := f.Write(c.tail); err != nil {
				c.failed = true
			}
		}
	}
	if len(c.tail) > 4*maxBytes {
		c.tail = append([]byte(nil), c.tail[len(c.tail)-2*maxBytes:]...)
	}
	var recent string
	show := c.update != nil && time.Since(c.shown) > 50*time.Millisecond
	if show {
		c.shown = time.Now()
		recent = string(c.tail[max(0, len(c.tail)-4096):])
	}
	c.mu.Unlock()
	if show {
		c.update(validUTF8(recent))
	}
	return len(p), nil
}

func (c *capture) finish() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.file != nil {
		c.file.Close()
	}
	if c.total <= maxBytes && c.lines <= maxLines {
		return validUTF8(string(c.tail))
	}
	t := c.tail
	if len(t) > maxBytes {
		t = t[len(t)-maxBytes:]
		if i := bytes.IndexByte(t, '\n'); i >= 0 && i < len(t)-1 {
			t = t[i+1:]
		} else {
			for len(t) > 0 && !utf8.RuneStart(t[0]) {
				t = t[1:]
			}
		}
	}
	lines := splitLines(string(t))
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	note := fmt.Sprintf("[Output truncated to the last %d lines of %d bytes total.", len(lines), c.total)
	if c.file != nil && !c.failed {
		note += " Full output: " + c.file.Name()
	}
	return note + "]\n" + validUTF8(strings.Join(lines, ""))
}
