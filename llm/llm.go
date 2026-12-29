// Package llm defines a provider-neutral conversation model and streaming
// clients for the Anthropic Messages API and OpenAI-compatible Chat
// Completions APIs, using only the standard library.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Block types. BlockRaw carries provider-specific content that must be sent
// back byte-for-byte but that the agent does not interpret.
const (
	BlockText       = "text"
	BlockThinking   = "thinking"
	BlockImage      = "image"
	BlockToolUse    = "tool_use"
	BlockToolResult = "tool_result"
	BlockRaw        = "raw"
)

type Block struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	// Signature authenticates an Anthropic thinking block.
	Signature string `json:"signature,omitempty"`
	// Field is the wire field an OpenAI-compatible server used for reasoning.
	Field string `json:"field,omitempty"`

	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// InvalidInput holds tool arguments that were not a JSON object.
	InvalidInput string `json:"invalidInput,omitempty"`

	ToolUseID string  `json:"toolUseId,omitempty"`
	Content   []Block `json:"content,omitempty"`
	IsError   bool    `json:"isError,omitempty"`

	MediaType string `json:"mediaType,omitempty"`
	Data      string `json:"data,omitempty"` // base64

	Raw json.RawMessage `json:"raw,omitempty"`
}

func Text(s string) Block { return Block{Type: BlockText, Text: s} }

// Stop reasons, normalized across providers.
const (
	StopEnd     = "end"
	StopTools   = "tool_use"
	StopLength  = "length"
	StopRefusal = "refusal"
	StopAborted = "aborted"
)

type Message struct {
	Role       Role    `json:"role"`
	Content    []Block `json:"content"`
	Provider   string  `json:"provider,omitempty"`
	Model      string  `json:"model,omitempty"`
	StopReason string  `json:"stopReason,omitempty"`
	Usage      *Usage  `json:"usage,omitempty"`
}

func UserText(s string) Message {
	return Message{Role: User, Content: []Block{Text(s)}}
}

// PlainText joins the text blocks of m.
func (m Message) PlainText() string {
	var parts []string
	for _, b := range m.Content {
		if b.Type == BlockText {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (m Message) ToolCalls() []Block {
	var out []Block
	for _, b := range m.Content {
		if b.Type == BlockToolUse {
			out = append(out, b)
		}
	}
	return out
}

// StripThinking returns a copy of msgs without thinking (and other opaque
// reasoning) blocks. Signed thinking is only valid behind the exact prefix that
// produced it, so it has to go whenever that prefix changes.
func StripThinking(msgs []Message) []Message {
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == Assistant {
			kept := make([]Block, 0, len(m.Content))
			for _, b := range m.Content {
				if b.Type != BlockThinking && !(b.Type == BlockRaw && b.Name == "redacted_thinking") {
					kept = append(kept, b)
				}
			}
			m.Content = kept
		}
		out = append(out, m)
	}
	return out
}

func HasThinking(msgs []Message) bool {
	for _, m := range msgs {
		for _, b := range m.Content {
			if b.Type == BlockThinking || (b.Type == BlockRaw && b.Name == "redacted_thinking") {
				return true
			}
		}
	}
	return false
}

type Usage struct {
	Input      int `json:"input"` // uncached input
	Output     int `json:"output"`
	CacheRead  int `json:"cacheRead"`
	CacheWrite int `json:"cacheWrite"`
}

func (u Usage) Prompt() int { return u.Input + u.CacheRead + u.CacheWrite }
func (u Usage) Total() int  { return u.Prompt() + u.Output }

func (u *Usage) Add(v Usage) {
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"input_schema"`
}

type Request struct {
	Model    Model
	System   string
	Tools    []ToolSpec
	Messages []Message
	// Effort is low, medium, high, xhigh, max, or empty for the provider default.
	Effort string
}

// Delta is a piece of a streaming response. Kind is one of the block types;
// for tool_use, Text is a fragment of the JSON arguments and Name is the tool.
type Delta struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Text string `json:"text"`
	// Start marks the beginning of a new block.
	Start bool `json:"start,omitempty"`
}

// Provider streams one model response. When ctx is cancelled it returns the
// partial message together with ctx's error.
type Provider interface {
	Name() string
	Stream(ctx context.Context, req Request, on func(Delta)) (Message, error)
}

// APIError is a failure reported by, or on the way to, a provider.
type APIError struct {
	Status     int // 0 for transport and mid-stream failures
	Type       string
	Message    string
	RetryAfter time.Duration
	Retryable  bool
}

func (e *APIError) Error() string {
	switch {
	case e.Status != 0 && e.Type != "":
		return fmt.Sprintf("API error %d (%s): %s", e.Status, e.Type, e.Message)
	case e.Status != 0:
		return fmt.Sprintf("API error %d: %s", e.Status, e.Message)
	default:
		return "API error: " + e.Message
	}
}

// IsBadRequest reports whether err is an HTTP 400 from the provider.
func IsBadRequest(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == 400
}
