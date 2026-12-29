package llm

import "strings"

// Model describes what the agent needs to know about a model. Prices are USD
// per million tokens and only feed the cost estimate in the UI.
type Model struct {
	ID            string `json:"id"`
	ContextWindow int    `json:"contextWindow,omitempty"`
	MaxTokens     int    `json:"maxTokens,omitempty"`
	// Thinking marks Anthropic models that take adaptive thinking and effort.
	Thinking bool `json:"thinking,omitempty"`
	// Fallback marks Anthropic models that support server-side fallbacks.
	Fallback bool `json:"-"`

	PriceIn         float64 `json:"priceIn,omitempty"`
	PriceOut        float64 `json:"priceOut,omitempty"`
	PriceCacheRead  float64 `json:"priceCacheRead,omitempty"`
	PriceCacheWrite float64 `json:"priceCacheWrite,omitempty"`
	// Prompts above LongPrompt tokens cost LongFactor times as much.
	LongPrompt int     `json:"-"`
	LongFactor float64 `json:"-"`
}

const DefaultModel = "claude-opus-5-6"

func claude(id string, in, out, cacheRead float64, fallback bool) Model {
	return Model{ID: id, ContextWindow: 1_000_000, MaxTokens: 128_000, Thinking: true, Fallback: fallback,
		PriceIn: in, PriceOut: out, PriceCacheRead: cacheRead, PriceCacheWrite: in * 1.25}
}

// Claude lists the built-in Anthropic models, best default first.
var Claude = func() []Model {
	haiku := claude("claude-haiku-5-5", 0.10, 0.50, 0.01, false)
	haiku.LongPrompt, haiku.LongFactor = 100_000, 5
	old := claude("claude-haiku-4-5", 1, 5, 0.10, false)
	old.ContextWindow, old.MaxTokens, old.Thinking = 200_000, 64_000, false
	return []Model{
		claude("claude-opus-5-6", 4, 20, 0.20, true),
		claude("claude-sonnet-5-6", 2, 10, 0.10, true),
		haiku,
		claude("claude-fable-5-2", 8, 40, 0.20, true),
		claude("claude-opus-5-5", 4, 20, 0.20, true),
		claude("claude-sonnet-5-5", 2, 10, 0.10, true),
		claude("claude-opus-5", 5, 25, 0.50, true),
		claude("claude-sonnet-5", 2, 10, 0.20, false),
		claude("claude-opus-4-8", 5, 25, 0.50, false),
		claude("claude-sonnet-4-6", 3, 15, 0.30, false),
		old,
	}
}()

// LookupClaude returns the built-in entry for id. Unknown IDs get
// current-generation behavior without prices, so newer models work unlisted.
func LookupClaude(id string) Model {
	for _, m := range Claude {
		if m.ID == id {
			return m
		}
	}
	return Model{ID: id, ContextWindow: 200_000, MaxTokens: 64_000, Thinking: strings.HasPrefix(id, "claude-")}
}

// Cost estimates the price of u in USD.
func (m Model) Cost(u Usage) float64 {
	c := (float64(u.Input)*m.PriceIn + float64(u.Output)*m.PriceOut +
		float64(u.CacheRead)*m.PriceCacheRead + float64(u.CacheWrite)*m.PriceCacheWrite) / 1e6
	if m.LongPrompt > 0 && u.Prompt() > m.LongPrompt {
		c *= m.LongFactor
	}
	return c
}
