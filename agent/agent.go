// Package agent implements the agent loop: call the model, run the tools it
// asks for, repeat until it stops asking. There is no step limit.
package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/soulfactorx/go-coding-agent/llm"
	"github.com/soulfactorx/go-coding-agent/tools"
)

// Event types.
const (
	EventUser       = "user_message"      // a user message entered the conversation
	EventDelta      = "delta"             // streaming model output
	EventAssistant  = "assistant_message" // a complete model response
	EventToolStart  = "tool_start"
	EventToolUpdate = "tool_update"
	EventToolEnd    = "tool_end"
	EventRetry      = "retry" // the partial response is discarded and requested again
	EventCompacting = "compacting"
	EventCompacted  = "compacted"
	EventNotice     = "notice"
)

// Event reports progress. Only the fields relevant to Type are set.
type Event struct {
	Type    string       `json:"type"`
	Message *llm.Message `json:"message,omitempty"`
	Delta   *llm.Delta   `json:"delta,omitempty"`
	Tool    *llm.Block   `json:"tool,omitempty"`
	Output  string       `json:"output,omitempty"`
	IsError bool         `json:"isError,omitempty"`
	Text    string       `json:"text,omitempty"`
}

// Agent holds one conversation. Configure the exported fields before Run and
// do not change them while it is running. Steer, FollowUp and Dequeue are safe
// to call at any time.
type Agent struct {
	Provider llm.Provider
	Model    llm.Model
	Effort   string
	System   string
	Tools    []tools.Tool
	Messages []llm.Message

	// Emit receives events one at a time while Run is active.
	Emit func(Event)
	// OnMessage is called for every message added to the history.
	OnMessage func(llm.Message) error
	// OnCompact is called when the history is replaced by a summary.
	OnCompact func(summary string, tokensBefore int) error
	// OnThinkingDropped is called when old thinking blocks were removed.
	OnThinkingDropped func() error

	mu     sync.Mutex
	steer  []llm.Message
	follow []llm.Message
}

const (
	maxRetries    = 4
	maxRetryWait  = 60 * time.Second
	maxTruncated  = 3
	bytesPerToken = 3 // deliberately pessimistic
	imageTokens   = 1600
)

// retryBase is the first backoff delay; tests shorten it.
var retryBase = time.Second

// ErrRefused is returned when the model declines to answer.
var ErrRefused = errors.New("the model declined this request")

// Steer queues a message for delivery as soon as the current response and its
// tool calls are finished.
func (a *Agent) Steer(m llm.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.steer = append(a.steer, m)
}

// FollowUp queues a message for delivery once the agent would otherwise stop.
func (a *Agent) FollowUp(m llm.Message) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.follow = append(a.follow, m)
}

// Dequeue removes and returns all undelivered messages.
func (a *Agent) Dequeue() []llm.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := append(a.steer, a.follow...)
	a.steer, a.follow = nil, nil
	return out
}

func (a *Agent) nextSteer() []llm.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.steer
	a.steer = nil
	return out
}

func (a *Agent) nextFollow() []llm.Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.steer) > 0 {
		out := a.steer
		a.steer = nil
		return out
	}
	if len(a.follow) == 0 {
		return nil
	}
	out := a.follow[:1:1]
	a.follow = a.follow[1:]
	return out
}

func (a *Agent) emit(e Event) {
	if a.Emit != nil {
		a.Emit(e)
	}
}

func (a *Agent) add(m llm.Message) error {
	a.Messages = append(a.Messages, m)
	if a.OnMessage != nil {
		return a.OnMessage(m)
	}
	return nil
}

func (a *Agent) addUser(msgs []llm.Message) error {
	for _, m := range msgs {
		if err := a.add(m); err != nil {
			return err
		}
		a.emit(Event{Type: EventUser, Message: &m})
	}
	return nil
}

func (a *Agent) request() llm.Request {
	specs := make([]llm.ToolSpec, len(a.Tools))
	for i, t := range a.Tools {
		specs[i] = t.ToolSpec
	}
	return llm.Request{Model: a.Model, System: a.System, Tools: specs, Messages: a.Messages, Effort: a.Effort}
}

// Run adds prompt to the conversation and works until the model is done and
// both queues are empty. A zero prompt continues from the current history.
func (a *Agent) Run(ctx context.Context, prompt llm.Message) error {
	if len(prompt.Content) > 0 {
		if err := a.addUser([]llm.Message{prompt}); err != nil {
			return err
		}
	}
	truncated := 0
	for {
		if a.ContextTokens() > a.compactAt() && len(a.Messages) > 1 {
			if err := a.Compact(ctx, ""); err != nil {
				return fmt.Errorf("automatic compaction: %w", err)
			}
		}
		msg, err := a.respond(ctx, true)
		if err != nil {
			if len(msg.Content) > 0 && ctx.Err() != nil {
				// Keep what the user already saw.
				if aerr := a.add(msg); aerr != nil {
					return aerr
				}
			}
			return err
		}
		for _, b := range msg.Content {
			if b.Type == llm.BlockRaw && b.Name == "fallback" {
				a.emit(Event{Type: EventNotice, Text: "The model declined part of this request; a fallback model answered."})
			}
		}
		if msg.StopReason == llm.StopRefusal {
			return ErrRefused
		}
		if len(msg.Content) > 0 {
			if err := a.add(msg); err != nil {
				return err
			}
		}
		a.emit(Event{Type: EventAssistant, Message: &msg})

		if calls := msg.ToolCalls(); len(calls) > 0 {
			runnable := msg.StopReason == llm.StopTools
			if err := a.add(a.runTools(ctx, calls, runnable)); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if runnable {
				truncated = 0
			} else if truncated++; truncated == maxTruncated {
				return errors.New("the response hit the output token limit repeatedly")
			}
			if err := a.addUser(a.nextSteer()); err != nil {
				return err
			}
			continue
		}
		if msg.StopReason == llm.StopLength {
			a.emit(Event{Type: EventNotice, Text: "The response was cut off at the output token limit."})
		}
		next := a.nextFollow()
		if next == nil {
			return nil
		}
		if err := a.addUser(next); err != nil {
			return err
		}
	}
}

// runTools executes calls in order and returns the message with their results.
// Every call gets a result, because providers reject histories where one is
// missing.
func (a *Agent) runTools(ctx context.Context, calls []llm.Block, runnable bool) llm.Message {
	byName := map[string]tools.Tool{}
	for _, t := range a.Tools {
		byName[t.Name] = t
	}
	out := llm.Message{Role: llm.User}
	for _, call := range calls {
		a.emit(Event{Type: EventToolStart, Tool: &call})
		var r tools.Result
		t, known := byName[call.Name]
		switch {
		case ctx.Err() != nil:
			r = errorResult("[Aborted by the user before it ran]")
		case !runnable:
			r = errorResult("Not executed: the response was cut off before it was complete. Try again in smaller steps.")
		case call.InvalidInput != "":
			r = errorResult("Not executed: the arguments were not a valid JSON object: " + call.InvalidInput)
		case !known:
			r = errorResult("Unknown tool " + call.Name)
		default:
			r = runTool(ctx, t, call, func(s string) {
				a.emit(Event{Type: EventToolUpdate, Tool: &call, Output: s})
			})
		}
		out.Content = append(out.Content, llm.Block{Type: llm.BlockToolResult, ToolUseID: call.ID, Content: r.Content, IsError: r.IsError})
		display := r.Display
		if display == "" {
			display = r.Text()
		}
		a.emit(Event{Type: EventToolEnd, Tool: &call, Output: display, IsError: r.IsError})
	}
	return out
}

func errorResult(s string) tools.Result {
	return tools.Result{Content: []llm.Block{llm.Text(s)}, IsError: true}
}

func runTool(ctx context.Context, t tools.Tool, call llm.Block, update func(string)) (r tools.Result) {
	defer func() {
		if p := recover(); p != nil {
			r = errorResult(fmt.Sprintf("tool crashed: %v", p))
		}
	}()
	return t.Run(ctx, call.Input, update)
}

// respond requests one model response, retrying transient failures.
func (a *Agent) respond(ctx context.Context, show bool) (llm.Message, error) {
	return a.stream(ctx, a.request(), show)
}

func (a *Agent) stream(ctx context.Context, req llm.Request, show bool) (llm.Message, error) {
	on := func(llm.Delta) {}
	if show {
		on = func(d llm.Delta) { a.emit(Event{Type: EventDelta, Delta: &d}) }
	}
	stripped := false
	for attempt := 0; ; attempt++ {
		msg, err := a.Provider.Stream(ctx, req, on)
		if err == nil {
			if stripped {
				// Dropping the old thinking fixed the request; keep it dropped.
				a.Messages = llm.StripThinking(a.Messages)
				a.emit(Event{Type: EventNotice, Text: "Earlier reasoning no longer matched this conversation and was dropped."})
				if a.OnThinkingDropped != nil {
					if err := a.OnThinkingDropped(); err != nil {
						return msg, err
					}
				}
			}
			return msg, nil
		}
		if ctx.Err() != nil {
			return msg, ctx.Err()
		}
		if llm.IsBadRequest(err) && !stripped && llm.HasThinking(req.Messages) {
			stripped = true
			req.Messages = llm.StripThinking(req.Messages)
			continue
		}
		var api *llm.APIError
		if !errors.As(err, &api) || !api.Retryable || attempt >= maxRetries || api.RetryAfter > maxRetryWait {
			return msg, err
		}
		wait := max(retryBase<<attempt, api.RetryAfter)
		a.emit(Event{Type: EventRetry, Text: fmt.Sprintf("%v; retrying in %s", err, wait.Round(time.Second))})
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return llm.Message{}, ctx.Err()
		}
	}
}

// ContextTokens estimates the size of the next request: the provider's own
// count for the last response, plus an estimate for everything added since.
func (a *Agent) ContextTokens() int {
	n := 0
	for i := len(a.Messages) - 1; i >= 0; i-- {
		m := a.Messages[i]
		if m.Usage != nil && m.Usage.Total() > 0 && m.StopReason != llm.StopAborted {
			return n + m.Usage.Total()
		}
		n += estimate(m.Content)
	}
	return n + len(a.System)/bytesPerToken
}

func estimate(blocks []llm.Block) int {
	n := 0
	for _, b := range blocks {
		n += (len(b.Text) + len(b.Input) + len(b.Raw)) / bytesPerToken
		if b.Type == llm.BlockImage {
			n += imageTokens
		}
		n += estimate(b.Content)
	}
	return n
}

// compactAt is the context size beyond which the history is summarized,
// leaving room for a full response.
func (a *Agent) compactAt() int {
	w := a.Model.ContextWindow
	if w == 0 {
		w = 128_000
	}
	return max(w-max(a.Model.MaxTokens, 16_000)-4_000, w/2)
}

const compactPrompt = `Stop working on the task for a moment and write a summary of this conversation. It will replace the conversation, so whoever continues sees only your summary. Do not call any tools.

Cover:
- the user's goal, and every requirement, constraint and preference they stated
- what has been done, with exact file paths
- decisions made and why, including approaches that failed
- the current state: what works, what is broken, the exact text of unresolved errors
- the next steps

Be specific and complete, but leave out anything that can be read again from the files.`

// SummaryMessage is how a compaction summary is presented to the model.
func SummaryMessage(summary string) llm.Message {
	return llm.UserText("The earlier conversation was replaced by this summary to free up context. Continue from here.\n\n<summary>\n" + summary + "\n</summary>")
}

// Compact replaces the history with a summary written by the model.
func (a *Agent) Compact(ctx context.Context, instructions string) error {
	if len(a.Messages) == 0 {
		return errors.New("nothing to compact")
	}
	before := a.ContextTokens()
	a.emit(Event{Type: EventCompacting})
	prompt := compactPrompt
	if instructions != "" {
		prompt += "\n\nAdditional instructions from the user: " + instructions
	}
	// Same system prompt, tools and history as a normal turn, so the prompt
	// cache is reused and thinking blocks stay valid.
	req := a.request()
	req.Messages = append(append([]llm.Message(nil), a.Messages...), llm.UserText(prompt))
	msg, err := a.stream(ctx, req, false)
	if err != nil {
		return err
	}
	summary := strings.TrimSpace(msg.PlainText())
	if msg.StopReason != llm.StopEnd || summary == "" {
		return fmt.Errorf("the model did not produce a summary (stop reason %q)", msg.StopReason)
	}
	a.Messages = []llm.Message{SummaryMessage(summary)}
	if a.OnCompact != nil {
		if err := a.OnCompact(summary, before); err != nil {
			return err
		}
	}
	a.emit(Event{Type: EventCompacted, Text: summary, Message: &llm.Message{Role: llm.Assistant, Usage: msg.Usage}})
	return nil
}
