package app

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/soulfactorx/go-coding-agent/agent"
	"github.com/soulfactorx/go-coding-agent/llm"
)

// Print runs a single prompt. In text mode it writes the final answer; in JSON
// mode it writes every event as one line.
func (a *App) Print(ctx context.Context, prompt llm.Message, asJSON bool, out, errOut io.Writer) error {
	for _, w := range a.Warnings {
		_, _ = io.WriteString(errOut, "warning: "+w+"\n")
	}
	var final string
	var writeErr error
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	a.Agent.Emit = func(e agent.Event) {
		if asJSON {
			if err := enc.Encode(e); err != nil && writeErr == nil {
				writeErr = err
			}
			return
		}
		switch e.Type {
		case agent.EventAssistant:
			final = e.Message.PlainText()
		case agent.EventNotice, agent.EventRetry:
			_, _ = io.WriteString(errOut, e.Text+"\n")
		}
	}
	if err := a.Agent.Run(ctx, prompt); err != nil {
		return err
	}
	if !asJSON {
		_, writeErr = io.WriteString(out, strings.TrimRight(final, "\n")+"\n")
	}
	return writeErr
}
