package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const (
	anthropicURL     = "https://api.anthropic.com"
	anthropicVersion = "2026-10-21"
	fallbackBeta     = "server-side-fallback-2026-07-01"
)

// Anthropic speaks the Messages API.
type Anthropic struct {
	ID        string // provider name; defaults to "anthropic"
	BaseURL   string // defaults to the public API
	APIKey    string // sent as x-api-key
	AuthToken string // sent as a bearer token when APIKey is empty
	Client    *http.Client
}

func (a *Anthropic) Name() string {
	if a.ID == "" {
		return "anthropic"
	}
	return a.ID
}

func (a *Anthropic) official() bool {
	return a.BaseURL == "" || strings.TrimRight(a.BaseURL, "/") == anthropicURL
}

type obj = map[string]any

func (a *Anthropic) body(req Request) (obj, []string) {
	maxTokens := req.Model.MaxTokens
	if maxTokens == 0 {
		maxTokens = 32000
	}
	body := obj{
		"model":         req.Model.ID,
		"max_tokens":    maxTokens,
		"stream":        true,
		"messages":      a.messages(req.Messages),
		"cache_control": obj{"type": "ephemeral"},
	}
	if req.System != "" {
		body["system"] = []obj{{"type": "text", "text": req.System, "cache_control": obj{"type": "ephemeral"}}}
	}
	if len(req.Tools) > 0 {
		tools := make([]obj, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = obj{"name": t.Name, "description": t.Description, "input_schema": t.Schema}
			// Gateways may reject the field, so only the real API gets it.
			if a.official() {
				tools[i]["eager_input_streaming"] = true
			}
		}
		body["tools"] = tools
	}
	if req.Model.Thinking {
		body["thinking"] = obj{"type": "adaptive", "display": "summarized"}
		if req.Effort != "" {
			body["output_config"] = obj{"effort": req.Effort}
		}
	}
	var betas []string
	if req.Model.Fallback && a.official() {
		body["fallbacks"] = "default"
		betas = append(betas, fallbackBeta)
	}
	return body, betas
}

func (a *Anthropic) messages(msgs []Message) []obj {
	out := make([]obj, 0, len(msgs))
	for _, m := range msgs {
		var content []obj
		for _, b := range m.Content {
			if w := a.block(b); w != nil {
				content = append(content, w)
			}
		}
		if len(content) > 0 {
			out = append(out, obj{"role": m.Role, "content": content})
		}
	}
	return out
}

func (a *Anthropic) block(b Block) obj {
	switch b.Type {
	case BlockText:
		if strings.TrimSpace(b.Text) == "" {
			return nil // the API rejects blank text blocks
		}
		return obj{"type": "text", "text": b.Text}
	case BlockThinking:
		if b.Signature == "" {
			return nil // reasoning from another provider
		}
		return obj{"type": "thinking", "thinking": b.Text, "signature": b.Signature}
	case BlockImage:
		return obj{"type": "image", "source": obj{"type": "base64", "media_type": b.MediaType, "data": b.Data}}
	case BlockToolUse:
		return obj{"type": "tool_use", "id": b.ID, "name": b.Name, "input": b.Input}
	case BlockToolResult:
		var content []obj
		for _, c := range b.Content {
			if w := a.block(c); w != nil {
				content = append(content, w)
			}
		}
		if len(content) == 0 {
			content = []obj{{"type": "text", "text": "(no output)"}}
		}
		r := obj{"type": "tool_result", "tool_use_id": b.ToolUseID, "content": content}
		if b.IsError {
			r["is_error"] = true
		}
		return r
	case BlockRaw:
		var w obj
		if json.Unmarshal(b.Raw, &w) != nil {
			return nil
		}
		return w
	}
	return nil
}

type anthropicUsage struct {
	Input      *int `json:"input_tokens"`
	Output     *int `json:"output_tokens"`
	CacheRead  *int `json:"cache_read_input_tokens"`
	CacheWrite *int `json:"cache_creation_input_tokens"`
}

func (w anthropicUsage) apply(u *Usage) {
	set := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	set(&u.Input, w.Input)
	set(&u.Output, w.Output)
	set(&u.CacheRead, w.CacheRead)
	set(&u.CacheWrite, w.CacheWrite)
}

type anthropicEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage anthropicUsage `json:"usage"`
	} `json:"message"`
	ContentBlock json.RawMessage `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage anthropicUsage `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (a *Anthropic) Stream(ctx context.Context, req Request, on func(Delta)) (Message, error) {
	msg := Message{Role: Assistant, Provider: a.Name(), Model: req.Model.ID, Usage: &Usage{}}
	body, betas := a.body(req)
	h := http.Header{}
	h.Set("anthropic-version", anthropicVersion)
	if len(betas) > 0 {
		h.Set("anthropic-beta", strings.Join(betas, ","))
	}
	if a.APIKey != "" {
		h.Set("x-api-key", a.APIKey)
	} else if a.AuthToken != "" {
		h.Set("Authorization", "Bearer "+a.AuthToken)
	}
	base := a.BaseURL
	if base == "" {
		base = anthropicURL
	}
	resp, err := post(ctx, a.Client, strings.TrimRight(base, "/")+"/v1/messages", h, body)
	if err != nil {
		finishPartial(&msg)
		return msg, err
	}
	defer resp.Body.Close()

	args := map[int]*strings.Builder{}
	stop, finished := "", false
	err = readSSE(resp.Body, func(data []byte) (bool, error) {
		var ev anthropicEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return false, err
		}
		switch ev.Type {
		case "message_start":
			ev.Message.Usage.apply(msg.Usage)
		case "content_block_start":
			b, err := parseAnthropicBlock(ev.ContentBlock)
			if err != nil {
				return false, err
			}
			if ev.Index != len(msg.Content) {
				return false, errors.New("content blocks out of order")
			}
			msg.Content = append(msg.Content, b)
			if b.Type == BlockToolUse {
				args[ev.Index] = &strings.Builder{}
			}
			if b.Type != BlockRaw {
				on(Delta{Kind: b.Type, Name: b.Name, Text: b.Text, Start: true})
			}
		case "content_block_delta":
			if ev.Index >= len(msg.Content) {
				return false, errors.New("delta for unknown content block")
			}
			b := &msg.Content[ev.Index]
			switch ev.Delta.Type {
			case "text_delta":
				b.Text += ev.Delta.Text
				on(Delta{Kind: BlockText, Text: ev.Delta.Text})
			case "thinking_delta":
				b.Text += ev.Delta.Thinking
				on(Delta{Kind: BlockThinking, Text: ev.Delta.Thinking})
			case "signature_delta":
				b.Signature += ev.Delta.Signature
			case "input_json_delta":
				if sb := args[ev.Index]; sb != nil {
					sb.WriteString(ev.Delta.PartialJSON)
					on(Delta{Kind: BlockToolUse, Name: b.Name, Text: ev.Delta.PartialJSON})
				}
			}
		case "message_delta":
			ev.Usage.apply(msg.Usage)
			if ev.Delta.StopReason != "" {
				stop = ev.Delta.StopReason
			}
		case "message_stop":
			finished = true
			return true, nil
		case "error":
			t := ev.Error.Type
			return false, &APIError{Type: t, Message: ev.Error.Message,
				Retryable: t == "overloaded_error" || t == "api_error" || t == "rate_limit_error" || t == "timeout_error"}
		}
		return false, nil
	})
	if err == nil && !finished {
		err = errors.New("connection closed before the response was complete")
	}
	if err != nil {
		finishPartial(&msg)
		return msg, streamErr(ctx, err)
	}
	for i, sb := range args {
		setInput(&msg.Content[i], sb.String())
	}
	msg.Content = trimFallback(msg.Content)
	switch stop {
	case "tool_use":
		msg.StopReason = StopTools
	case "max_tokens", "model_context_window_exceeded":
		msg.StopReason = StopLength
	case "refusal":
		msg.StopReason = StopRefusal
	case "end_turn", "stop_sequence":
		msg.StopReason = StopEnd
	default:
		msg.StopReason = stop
	}
	return msg, nil
}

func parseAnthropicBlock(raw json.RawMessage) (Block, error) {
	var w struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature"`
		ID        string `json:"id"`
		Name      string `json:"name"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return Block{}, err
	}
	switch w.Type {
	case "text":
		return Text(w.Text), nil
	case "thinking":
		return Block{Type: BlockThinking, Text: w.Thinking, Signature: w.Signature}, nil
	case "tool_use":
		return Block{Type: BlockToolUse, ID: w.ID, Name: w.Name}, nil
	}
	return Block{Type: BlockRaw, Name: w.Type, Raw: append(json.RawMessage(nil), raw...)}, nil
}

// trimFallback applies the replay rule for responses in which a second model
// took over mid-output: reasoning and tool calls before the last switch point
// belong to the declined attempt and must not be sent back (or executed).
func trimFallback(blocks []Block) []Block {
	last := -1
	for i, b := range blocks {
		if b.Type == BlockRaw && b.Name == "fallback" {
			last = i
		}
	}
	if last < 0 {
		return blocks
	}
	var out []Block
	for i, b := range blocks {
		if i >= last || b.Type == BlockText || (b.Type == BlockRaw && b.Name == "fallback") {
			out = append(out, b)
		}
	}
	return out
}
