package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/soulfactorx/go-coding-agent/llm"
	"github.com/soulfactorx/go-coding-agent/tools"
)

// script is a provider that plays back responses.
type script struct {
	steps []func(llm.Request) (llm.Message, error)
	reqs  []llm.Request
}

func (s *script) Name() string { return "script" }

func (s *script) Stream(ctx context.Context, r llm.Request, _ func(llm.Delta)) (llm.Message, error) {
	r.Messages = append([]llm.Message(nil), r.Messages...)
	s.reqs = append(s.reqs, r)
	if len(s.steps) == 0 {
		return llm.Message{}, errors.New("script exhausted")
	}
	f := s.steps[0]
	s.steps = s.steps[1:]
	return f(r)
}

func say(t string) func(llm.Request) (llm.Message, error) {
	return func(llm.Request) (llm.Message, error) {
		return llm.Message{Role: llm.Assistant, StopReason: llm.StopEnd, Content: []llm.Block{llm.Text(t)}}, nil
	}
}

func call(stop string, names ...string) func(llm.Request) (llm.Message, error) {
	return func(llm.Request) (llm.Message, error) {
		m := llm.Message{Role: llm.Assistant, StopReason: stop}
		for _, n := range names {
			m.Content = append(m.Content, llm.Block{Type: llm.BlockToolUse, ID: "id-" + n, Name: n, Input: json.RawMessage("{}")})
		}
		return m, nil
	}
}

func failWith(err error) func(llm.Request) (llm.Message, error) {
	return func(llm.Request) (llm.Message, error) { return llm.Message{}, err }
}

func tool(name string, f func()) tools.Tool {
	return tools.Tool{ToolSpec: llm.ToolSpec{Name: name}, Run: func(context.Context, json.RawMessage, func(string)) tools.Result {
		f()
		return tools.Result{Content: []llm.Block{llm.Text(name + " done")}}
	}}
}

func roles(msgs []llm.Message) string {
	var out []string
	for _, m := range msgs {
		out = append(out, string(m.Role))
	}
	return strings.Join(out, " ")
}

func TestLoopAndQueues(t *testing.T) {
	p := &script{steps: []func(llm.Request) (llm.Message, error){call(llm.StopTools, "a", "missing"), say("one"), say("two")}}
	a := &Agent{Provider: p}
	a.FollowUp(llm.UserText("later"))
	a.Tools = []tools.Tool{tool("a", func() { a.Steer(llm.UserText("steer")) })}
	if err := a.Run(context.Background(), llm.UserText("go")); err != nil {
		t.Fatal(err)
	}
	if got := roles(a.Messages); got != "user assistant user user assistant user assistant" {
		t.Fatal(got)
	}
	results := a.Messages[2].Content
	if len(results) != 2 || results[0].IsError || !results[1].IsError {
		t.Errorf("results %+v", results)
	}
	if a.Messages[3].PlainText() != "steer" || a.Messages[5].PlainText() != "later" {
		t.Error("queued messages out of order")
	}
	// Requests only ever grow, which keeps caches and signed thinking valid.
	for i := 1; i < len(p.reqs); i++ {
		old, _ := json.Marshal(p.reqs[i-1].Messages)
		cur, _ := json.Marshal(p.reqs[i].Messages[:len(p.reqs[i-1].Messages)])
		if string(old) != string(cur) {
			t.Errorf("request %d rewrote history", i)
		}
	}
}

func TestTruncatedCallsDoNotRun(t *testing.T) {
	c := call(llm.StopLength, "a")
	a := &Agent{Provider: &script{steps: []func(llm.Request) (llm.Message, error){c, c, c, c}},
		Tools: []tools.Tool{tool("a", func() { t.Error("ran a truncated call") })}}
	if err := a.Run(context.Background(), llm.UserText("go")); err == nil {
		t.Error("expected an error after repeated truncation")
	}
}

func TestRetry(t *testing.T) {
	retryBase = time.Millisecond
	defer func() { retryBase = time.Second }()
	busy := failWith(&llm.APIError{Status: 529, Retryable: true})
	p := &script{steps: []func(llm.Request) (llm.Message, error){busy, busy, say("ok")}}
	a := &Agent{Provider: p}
	if err := a.Run(context.Background(), llm.UserText("go")); err != nil || len(p.reqs) != 3 {
		t.Errorf("%v after %d requests", err, len(p.reqs))
	}
	p = &script{steps: []func(llm.Request) (llm.Message, error){failWith(&llm.APIError{Status: 401}), say("no")}}
	a = &Agent{Provider: p}
	if err := a.Run(context.Background(), llm.UserText("go")); err == nil || len(p.reqs) != 1 {
		t.Error("retried a permanent failure")
	}
}

func TestRejectedThinkingIsDropped(t *testing.T) {
	thought := llm.Message{Role: llm.Assistant, Content: []llm.Block{{Type: llm.BlockThinking, Signature: "s"}, llm.Text("x")}}
	bad := failWith(&llm.APIError{Status: 400})
	dropped := false
	a := &Agent{Provider: &script{steps: []func(llm.Request) (llm.Message, error){bad, say("ok")}},
		Messages:          []llm.Message{llm.UserText("q"), thought},
		OnThinkingDropped: func() error { dropped = true; return nil }}
	if err := a.Run(context.Background(), llm.UserText("go")); err != nil || !dropped || llm.HasThinking(a.Messages) {
		t.Errorf("err %v, dropped %v", err, dropped)
	}
	// A 400 with another cause must leave the history alone.
	a = &Agent{Provider: &script{steps: []func(llm.Request) (llm.Message, error){bad, bad}}, Messages: []llm.Message{llm.UserText("q"), thought}}
	if err := a.Run(context.Background(), llm.UserText("go")); err == nil || !llm.HasThinking(a.Messages) {
		t.Error("history changed by an unrelated error")
	}
}

func TestAbortDuringTools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{Provider: &script{steps: []func(llm.Request) (llm.Message, error){call(llm.StopTools, "a", "b")}}}
	a.Tools = []tools.Tool{tool("a", cancel), tool("b", func() { t.Error("b ran after the abort") })}
	if err := a.Run(ctx, llm.UserText("go")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if last := a.Messages[len(a.Messages)-1]; len(last.Content) != 2 {
		t.Error("every call needs a result")
	}
}

func TestAutoCompaction(t *testing.T) {
	big := func(llm.Request) (llm.Message, error) {
		m, _ := call(llm.StopTools, "a")(llm.Request{})
		m.Usage = &llm.Usage{Input: 90_000}
		return m, nil
	}
	p := &script{steps: []func(llm.Request) (llm.Message, error){big, say("the summary"), say("done")}}
	saved := ""
	a := &Agent{Provider: p, Model: llm.Model{ContextWindow: 100_000}, Tools: []tools.Tool{tool("a", func() {})},
		OnCompact: func(s string, _ int) error { saved = s; return nil }}
	if err := a.Run(context.Background(), llm.UserText("go")); err != nil {
		t.Fatal(err)
	}
	if saved != "the summary" || roles(a.Messages) != "user assistant" || !strings.Contains(a.Messages[0].PlainText(), "the summary") {
		t.Errorf("saved %q, history %s", saved, roles(a.Messages))
	}
	if len(p.reqs[1].Tools) != 1 {
		t.Error("the summary request must keep the same tools")
	}
}
