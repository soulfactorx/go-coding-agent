package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serve answers every request with body and records the last request.
func serve(t *testing.T, status int, body string) (*httptest.Server, *map[string]any, *http.Header) {
	t.Helper()
	got, hdr := &map[string]any{}, &http.Header{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		*got = map[string]any{}
		_ = json.Unmarshal(raw, got)
		*hdr = r.Header.Clone()
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s, got, hdr
}

func sse(events ...string) string {
	return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
}

func TestAnthropicStream(t *testing.T) {
	srv, got, hdr := serve(t, 200, "event: ping\n"+sse(
		`{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"안녕"}}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"t1","name":"read","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"pa"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"th\":\"x\"}"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`,
		`{"type":"message_stop"}`))
	p := &Anthropic{BaseURL: srv.URL, APIKey: "k"}
	req := Request{Model: LookupClaude(DefaultModel), System: "sys", Effort: "high", Messages: []Message{UserText("hi")},
		Tools: []ToolSpec{{Name: "read", Description: "d", Schema: json.RawMessage(`{"type":"object"}`)}}}
	m, err := p.Stream(context.Background(), req, func(Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if m.StopReason != StopTools || len(m.Content) != 3 || m.Content[1].Text != "안녕" || string(m.Content[2].Input) != `{"path":"x"}` {
		t.Fatalf("unexpected message %+v", m)
	}
	if *m.Usage != (Usage{Input: 3, CacheRead: 10, Output: 42}) {
		t.Errorf("usage %+v", *m.Usage)
	}
	if hdr.Get("x-api-key") != "k" || hdr.Get("anthropic-version") == "" {
		t.Error("missing headers")
	}
	if hdr.Get("anthropic-beta") != "" || (*got)["fallbacks"] != nil {
		t.Error("API-only features sent to a custom endpoint")
	}
	if (*got)["output_config"].(map[string]any)["effort"] != "high" {
		t.Error("effort not sent")
	}

	// An empty but signed thinking block must be replayed.
	req.Messages = append(req.Messages, m)
	if _, err := p.Stream(context.Background(), req, func(Delta) {}); err != nil {
		t.Fatal(err)
	}
	back := (*got)["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if first := back[0].(map[string]any); len(back) != 3 || first["type"] != "thinking" || first["thinking"] != "" || first["signature"] != "sig" {
		t.Errorf("replayed %v", back)
	}
}

func TestAnthropicFailures(t *testing.T) {
	start := `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"part"}}`
	tool := `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"t","name":"bash"}}`
	for name, c := range map[string]struct {
		status    int
		body      string
		retryable bool
	}{
		"overloaded":  {529, `{"error":{"type":"overloaded_error","message":"busy"}}`, true},
		"bad request": {400, `{"error":{"type":"invalid_request_error","message":"no"}}`, false},
		"mid-stream":  {200, sse(start, tool, `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`), true},
		"cut off":     {200, sse(start, tool), true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _, _ := serve(t, c.status, c.body)
			m, err := (&Anthropic{BaseURL: srv.URL}).Stream(context.Background(), Request{}, func(Delta) {})
			var api *APIError
			if !errors.As(err, &api) || api.Retryable != c.retryable {
				t.Fatalf("got %#v", err)
			}
			if c.status != 200 && api.RetryAfter != 7*time.Second {
				t.Errorf("retry-after %v", api.RetryAfter)
			}
			if len(m.ToolCalls()) != 0 {
				t.Error("interrupted tool call kept")
			}
		})
	}
}

func TestMalformedToolInputIsNotExecuted(t *testing.T) {
	for _, raw := range []string{`{"path":"x`, `[1]`, `null`} {
		var b Block
		setInput(&b, raw)
		if b.InvalidInput != raw || string(b.Input) != "{}" {
			t.Errorf("%s: %+v", raw, b)
		}
	}
}

func TestTrimFallback(t *testing.T) {
	fb := Block{Type: BlockRaw, Name: "fallback", Raw: json.RawMessage(`{"type":"fallback"}`)}
	got := trimFallback([]Block{{Type: BlockThinking}, Text("a"), {Type: BlockToolUse, ID: "old"}, fb, {Type: BlockToolUse, ID: "new"}})
	if len(got) != 3 || got[0].Text != "a" || got[1].Name != "fallback" || got[2].ID != "new" {
		t.Errorf("%+v", got)
	}
}

func TestOpenAIStream(t *testing.T) {
	srv, got, _ := serve(t, 200, sse(
		`{"choices":[{"delta":{"role":"assistant","reasoning_content":"hmm"}}]}`,
		`{"choices":[{"delta":{"content":"ok"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"bash","arguments":"{\"command\":"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ls\"}"}}]}}]}`,
		`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":60}}}`,
		`[DONE]`))
	p := &OpenAI{BaseURL: srv.URL}
	req := Request{Model: Model{ID: "m"}, System: "s", Messages: []Message{UserText("hi")}}
	m, err := p.Stream(context.Background(), req, func(Delta) {})
	if err != nil {
		t.Fatal(err)
	}
	if calls := m.ToolCalls(); m.StopReason != StopTools || len(calls) != 1 || string(calls[0].Input) != `{"command":"ls"}` {
		t.Fatalf("%+v", m)
	}
	if *m.Usage != (Usage{Input: 40, CacheRead: 60, Output: 5}) {
		t.Errorf("usage %+v", *m.Usage)
	}

	req.Messages = append(req.Messages, m, Message{Role: User, Content: []Block{
		{Type: BlockToolResult, ToolUseID: "c1", Content: []Block{{Type: BlockImage, MediaType: "image/png", Data: "AA"}}}}})
	if _, err := p.Stream(context.Background(), req, func(Delta) {}); err != nil {
		t.Fatal(err)
	}
	var roles []string
	msgs := (*got)["messages"].([]any)
	for _, m := range msgs {
		roles = append(roles, m.(map[string]any)["role"].(string))
	}
	if strings.Join(roles, " ") != "system user assistant tool user" {
		t.Errorf("roles %v", roles)
	}
	if msgs[2].(map[string]any)["reasoning_content"] != "hmm" {
		t.Error("reasoning not returned to the server that produced it")
	}
}

func TestCancelKeepsPartialText(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, sse(`{"choices":[{"delta":{"content":"partial"}}]}`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	m, err := (&OpenAI{BaseURL: srv.URL}).Stream(ctx, Request{}, func(Delta) { cancel() })
	if !errors.Is(err, context.Canceled) || m.PlainText() != "partial" || m.StopReason != StopAborted {
		t.Errorf("%+v, %v", m, err)
	}
}
