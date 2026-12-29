// Package config loads settings, context files, skills and prompt templates,
// and builds the system prompt.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/soulfactorx/go-coding-agent/llm"
)

// ProviderConfig describes an API endpoint in settings.json.
type ProviderConfig struct {
	API       string      `json:"api"` // "anthropic" or "openai"
	BaseURL   string      `json:"baseUrl"`
	APIKeyEnv string      `json:"apiKeyEnv"`
	Models    []llm.Model `json:"models"`
}

// Settings is the content of settings.json. It is only ever read from the
// user's own configuration directory: a project cannot redirect API traffic.
type Settings struct {
	Provider  string                    `json:"provider"`
	Model     string                    `json:"model"`
	Effort    string                    `json:"thinking"`
	Tools     []string                  `json:"tools"`
	Providers map[string]ProviderConfig `json:"providers"`
}

// Dir returns the configuration directory, $GCA_HOME or ~/.gca.
func Dir() (string, error) {
	if d := os.Getenv("GCA_HOME"); d != "" {
		return filepath.Abs(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gca"), nil
}

// Load reads settings.json from dir and adds the built-in providers.
func Load(dir string) (Settings, error) {
	var s Settings
	p := filepath.Join(dir, "settings.json")
	data, err := os.ReadFile(p)
	if err == nil {
		if err := json.Unmarshal(data, &s); err != nil {
			return s, fmt.Errorf("%s: %w", p, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	all := map[string]ProviderConfig{
		"anthropic":  {API: "anthropic", APIKeyEnv: "ANTHROPIC_API_KEY", Models: llm.Claude},
		"openai":     {API: "openai", BaseURL: "https://api.openai.com/v1", APIKeyEnv: "OPENAI_API_KEY"},
		"openrouter": {API: "openai", BaseURL: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY"},
		"ollama":     {API: "openai", BaseURL: "http://localhost:11434/v1"},
	}
	for name, c := range s.Providers {
		if c.API != "anthropic" && c.API != "openai" {
			return s, fmt.Errorf("%s: provider %q: api must be \"anthropic\" or \"openai\"", p, name)
		}
		if c.API == "openai" && c.BaseURL == "" {
			return s, fmt.Errorf("%s: provider %q: baseUrl is required", p, name)
		}
		all[name] = c
	}
	s.Providers = all
	return s, nil
}

// Efforts lists the thinking levels in increasing order.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// ValidEffort reports whether e is a thinking level or empty (the default).
func ValidEffort(e string) bool {
	if e == "" {
		return true
	}
	for _, v := range Efforts {
		if v == e {
			return true
		}
	}
	return false
}

// Resolve turns a model reference, "model" or "provider/model", into a client
// and model description. provider applies when ref names none.
func (s Settings) Resolve(provider, ref string) (llm.Provider, llm.Model, error) {
	if head, rest, found := strings.Cut(ref, "/"); found && provider == "" {
		if _, known := s.Providers[head]; known {
			provider, ref = head, rest
		}
	}
	if provider == "" {
		provider = s.Provider
	}
	if provider == "" {
		provider = "anthropic"
	}
	c, known := s.Providers[provider]
	if !known {
		names := make([]string, 0, len(s.Providers))
		for n := range s.Providers {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, llm.Model{}, fmt.Errorf("unknown provider %q (known: %s)", provider, strings.Join(names, ", "))
	}
	if ref == "" {
		switch {
		case provider == "anthropic":
			ref = llm.DefaultModel
		case len(c.Models) > 0:
			ref = c.Models[0].ID
		default:
			return nil, llm.Model{}, fmt.Errorf("provider %q has no default model; choose one with --model", provider)
		}
	}
	model := llm.Model{ID: ref}
	if c.API == "anthropic" {
		model = llm.LookupClaude(ref)
	}
	for _, m := range c.Models {
		if m.ID == ref {
			model = m
		}
	}
	key := ""
	if c.APIKeyEnv != "" {
		key = os.Getenv(c.APIKeyEnv)
	}
	if c.API == "anthropic" {
		a := &llm.Anthropic{ID: provider, BaseURL: c.BaseURL, APIKey: key}
		if provider == "anthropic" && key == "" {
			a.AuthToken = os.Getenv("ANTHROPIC_AUTH_TOKEN")
			key = a.AuthToken
		}
		if key == "" && c.APIKeyEnv != "" {
			return nil, model, missingKey(provider, c.APIKeyEnv)
		}
		return a, model, nil
	}
	if key == "" && c.APIKeyEnv != "" {
		return nil, model, missingKey(provider, c.APIKeyEnv)
	}
	return &llm.OpenAI{ID: provider, BaseURL: c.BaseURL, APIKey: key}, model, nil
}

func missingKey(provider, env string) error {
	return fmt.Errorf("no credentials for provider %q: set %s", provider, env)
}

// ModelRefs lists the configured models as "provider/model".
func (s Settings) ModelRefs() []string {
	var out []string
	for name, c := range s.Providers {
		if name == "anthropic" {
			continue
		}
		for _, m := range c.Models {
			out = append(out, name+"/"+m.ID)
		}
	}
	sort.Strings(out)
	var first []string
	for _, m := range s.Providers["anthropic"].Models {
		first = append(first, "anthropic/"+m.ID)
	}
	return append(first, out...)
}
