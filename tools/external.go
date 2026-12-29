package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/soulfactorx/go-coding-agent/llm"
)

var toolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// External loads an executable as a tool. This is the extension mechanism: any
// language works, and the contract is two invocations.
//
//	prog --describe   prints {"name", "description", "input_schema"} as JSON
//	prog              gets the arguments as JSON on stdin and prints the result
//
// A non-zero exit status marks the result as an error.
func External(ctx context.Context, cwd, prog string) (Tool, error) {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dctx, prog, "--describe")
	cmd.Dir = cwd
	killGroup(cmd)
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return Tool{}, fmt.Errorf("%s --describe: %w", prog, err)
	}
	var spec llm.ToolSpec
	if err := json.Unmarshal(out, &spec); err != nil {
		return Tool{}, fmt.Errorf("%s --describe: %w", prog, err)
	}
	var schema map[string]any
	if !toolName.MatchString(spec.Name) || spec.Description == "" || json.Unmarshal(spec.Schema, &schema) != nil || schema["type"] != "object" {
		return Tool{}, fmt.Errorf("%s --describe: need a valid name, a description and an object input_schema", prog)
	}
	return Tool{ToolSpec: spec, Run: func(ctx context.Context, input json.RawMessage, update func(string)) Result {
		cmd := exec.CommandContext(ctx, prog)
		cmd.Dir = cwd
		cmd.Stdin = bytes.NewReader(input)
		killGroup(cmd)
		cmd.WaitDelay = 500 * time.Millisecond
		c := &capture{update: update}
		cmd.Stdout, cmd.Stderr = c, c
		err := cmd.Run()
		text := c.finish()
		if ctx.Err() != nil {
			return fail("%s", strings.TrimSpace(text+"\n[Aborted by the user]"))
		}
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			return fail("%s", strings.TrimSpace(text+"\n["+err.Error()+"]"))
		}
		return ok(text)
	}}, nil
}
