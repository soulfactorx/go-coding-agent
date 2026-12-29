package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// OpenAI speaks the Chat Completions API, which most other hosted and local
// servers (OpenRouter, Ollama, vLLM, llama.cpp, ...) also implement.
type OpenAI struct {
	ID      string
	BaseURL string // including the version segment, e.g. https://api.openai.com/v1
	APIKey  string
	Client  *http.Client
}

func (o *OpenAI) Name() string {
	if o.ID == "" {
		return "openai"
	}
	return o.ID
}

func (o *OpenAI) body(req Request) obj {
	body := obj{
		"model":          req.Model.ID,
		"stream":         true,
		"stream_options": obj{"include_usage": true},
		"messages":       o.messages(req),
	}
	if req.Model.MaxTokens > 0 {
		body["max_completion_tokens"] = req.Model.MaxTokens
	}
	if req.Effort != "" {
		body["reasoning_effort"] = req.Effort
	}
	if len(req.Tools) > 0 {
		tools := make([]obj, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = obj{"type": "function", "function": obj{
				"name": t.Name, "description": t.Description, "parameters": t.Schema}}
		}
		body["tools"] = tools
	}
	return body
}

func (o *OpenAI) messages(req Request) []obj {
	var out []obj
	if req.System != "" {
		out = append(out, obj{"role": "system", "content": req.System})
	}
	for _, m := range req.Messages {
		if m.Role == Assistant {
			if w := o.assistant(m, req.Model.ID); w != nil {
				out = append(out, w)
			}
			continue
		}
		var parts []obj
		for _, b := range m.Content {
			switch b.Type {
			case BlockText:
				parts = append(parts, obj{"type": "text", "text": b.Text})
			case BlockImage:
				parts = append(parts, imagePart(b))
			case BlockToolResult:
				var texts []string
				for _, c := range b.Content {
					if c.Type == BlockText {
						texts = append(texts, c.Text)
					} else if c.Type == BlockImage {
						// Tool messages are text-only; images follow as user content.
						texts = append(texts, "(image attached below)")
						parts = append(parts, imagePart(c))
					}
				}
				text := strings.Join(texts, "\n")
				if text == "" {
					text = "(no output)"
				}
				if b.IsError {
					text = "Error: " + text
				}
				out = append(out, obj{"role": "tool", "tool_call_id": b.ToolUseID, "content": text})
			}
		}
		if len(parts) == 1 && parts[0]["type"] == "text" {
			out = append(out, obj{"role": "user", "content": parts[0]["text"]})
		} else if len(parts) > 0 {
			out = append(out, obj{"role": "user", "content": parts})
		}
	}
	return out
}

func imagePart(b Block) obj {
	return obj{"type": "image_url", "image_url": obj{"url": "data:" + b.MediaType + ";base64," + b.Data}}
}

func (o *OpenAI) assistant(m Message, model string) obj {
	w := obj{"role": "assistant"}
	if t := m.PlainText(); t != "" {
		w["content"] = t
	}
	var calls []obj
	for _, b := range m.Content {
		switch b.Type {
		case BlockToolUse:
			calls = append(calls, obj{"id": b.ID, "type": "function",
				"function": obj{"name": b.Name, "arguments": string(b.Input)}})
		case BlockThinking:
			// Some reasoning servers require their own field back in a tool loop.
			if b.Field != "" && m.Provider == o.Name() && m.Model == model {
				w[b.Field] = b.Text
			}
		}
	}
	if calls != nil {
		w["tool_calls"] = calls
	}
	if w["content"] == nil && calls == nil {
		return nil
	}
	return w
}

type openAIChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Refusal          string `json:"refusal"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
		Details    struct {
			Cached int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (o *OpenAI) Stream(ctx context.Context, req Request, on func(Delta)) (Message, error) {
	msg := Message{Role: Assistant, Provider: o.Name(), Model: req.Model.ID, Usage: &Usage{}}
	h := http.Header{}
	if o.APIKey != "" {
		h.Set("Authorization", "Bearer "+o.APIKey)
	}
	resp, err := post(ctx, o.Client, strings.TrimRight(o.BaseURL, "/")+"/chat/completions", h, o.body(req))
	if err != nil {
		finishPartial(&msg)
		return msg, err
	}
	defer resp.Body.Close()

	type call struct {
		id, name string
		args     strings.Builder
	}
	calls := map[int]*call{}
	finish := ""
	appendTo := func(kind, field, s string) {
		if s == "" {
			return
		}
		n := len(msg.Content)
		start := n == 0 || msg.Content[n-1].Type != kind
		if start {
			msg.Content = append(msg.Content, Block{Type: kind, Field: field})
			n++
		}
		msg.Content[n-1].Text += s
		on(Delta{Kind: kind, Text: s, Start: start})
	}
	err = readSSE(resp.Body, func(data []byte) (bool, error) {
		if strings.TrimSpace(string(data)) == "[DONE]" {
			return true, nil
		}
		var ch openAIChunk
		if err := json.Unmarshal(data, &ch); err != nil {
			return false, err
		}
		if ch.Error != nil {
			return false, &APIError{Message: ch.Error.Message, Retryable: true}
		}
		if u := ch.Usage; u != nil {
			msg.Usage.CacheRead = u.Details.Cached
			msg.Usage.Input = u.Prompt - u.Details.Cached
			msg.Usage.Output = u.Completion
		}
		if len(ch.Choices) == 0 {
			return false, nil
		}
		c := ch.Choices[0]
		if c.Delta.ReasoningContent != "" {
			appendTo(BlockThinking, "reasoning_content", c.Delta.ReasoningContent)
		} else {
			appendTo(BlockThinking, "reasoning", c.Delta.Reasoning)
		}
		appendTo(BlockText, "", c.Delta.Content)
		appendTo(BlockText, "", c.Delta.Refusal)
		for _, tc := range c.Delta.ToolCalls {
			k := calls[tc.Index]
			if k == nil {
				k = &call{}
				calls[tc.Index] = k
			}
			if tc.ID != "" {
				k.id = tc.ID
			}
			start := k.name == "" && tc.Function.Name != ""
			if start {
				k.name = tc.Function.Name
			}
			k.args.WriteString(tc.Function.Arguments)
			on(Delta{Kind: BlockToolUse, Name: k.name, Text: tc.Function.Arguments, Start: start})
		}
		if c.FinishReason != "" {
			finish = c.FinishReason
		}
		return false, nil
	})
	if err == nil && finish == "" {
		err = errors.New("connection closed before the response was complete")
	}
	if err != nil {
		finishPartial(&msg)
		return msg, streamErr(ctx, err)
	}
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		k := calls[i]
		if k.id == "" {
			k.id = fmt.Sprintf("call_%d_%d", len(req.Messages), i)
		}
		b := Block{Type: BlockToolUse, ID: k.id, Name: k.name}
		setInput(&b, k.args.String())
		msg.Content = append(msg.Content, b)
	}
	switch {
	case finish == "length":
		msg.StopReason = StopLength
	case finish == "content_filter":
		msg.StopReason = StopRefusal
	case len(calls) > 0: // some servers report "stop" even with tool calls
		msg.StopReason = StopTools
	default:
		msg.StopReason = StopEnd
	}
	return msg, nil
}
