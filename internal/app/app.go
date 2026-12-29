// Package app connects configuration, sessions, tools and the agent, and
// implements the interactive and non-interactive front ends.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/soulfactorx/go-coding-agent/agent"
	"github.com/soulfactorx/go-coding-agent/internal/config"
	"github.com/soulfactorx/go-coding-agent/llm"
	"github.com/soulfactorx/go-coding-agent/session"
	"github.com/soulfactorx/go-coding-agent/tools"
)

// Options are the command line choices.
type Options struct {
	Provider, Model, Effort string
	Tools                   []string // nil means the default set
	NoTools                 bool
	ExternalTools           []string // executables given with --tool
	SystemPrompt            string
	AppendSystemPrompt      string
	NoContextFiles          bool
	NoSession               bool
	Continue                bool
	Session                 string // path of a session to open
}

// App is the state shared by the front ends.
type App struct {
	Dir, Cwd string
	Settings config.Settings
	Context  []config.ContextFile
	Skills   []config.Skill
	Prompts  []config.Prompt
	Agent    *agent.Agent
	Session  *session.Session
	Warnings []string

	opts      Options
	toolsHash string
	sessions  string // directory, empty when sessions are off
}

// SystemPromptFor returns the system prompt a new session would use. It needs
// no credentials.
func SystemPromptFor(ctx context.Context, opts Options) (string, error) {
	a, err := load(ctx, opts)
	if err != nil {
		return "", err
	}
	return a.SystemPrompt()
}

// load reads configuration, resources and tools.
func load(ctx context.Context, opts Options) (*App, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	a := &App{Dir: dir, Cwd: cwd, opts: opts, Agent: &agent.Agent{}}
	if a.Settings, err = config.Load(dir); err != nil {
		return nil, err
	}
	if !opts.NoContextFiles {
		a.Context = config.ContextFiles(dir, cwd)
	}
	a.Skills = config.Skills(dir, cwd)
	a.Prompts = config.Prompts(dir, cwd)
	if err := a.loadTools(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

// New loads everything and opens or creates the session.
func New(ctx context.Context, opts Options) (*App, error) {
	a, err := load(ctx, opts)
	if err != nil {
		return nil, err
	}
	if !opts.NoSession {
		a.sessions = filepath.Join(a.Dir, "sessions")
	}
	effort := opts.Effort
	if effort == "" {
		effort = a.Settings.Effort
	}
	if !config.ValidEffort(effort) {
		return nil, fmt.Errorf("unknown thinking level %q (use %s)", effort, strings.Join(config.Efforts, ", "))
	}
	a.Agent.Effort = effort

	a.Agent.OnMessage = func(m llm.Message) error { return a.Session.AppendMessage(m) }
	a.Agent.OnCompact = func(s string, n int) error { return a.Session.AppendCompaction(s, n) }
	a.Agent.OnThinkingDropped = func() error { return a.Session.AppendSystem(a.Agent.System, a.toolsHash) }

	switch {
	case opts.Session != "":
		return a, a.Open(opts.Session)
	case opts.Continue:
		list, err := session.List(a.sessions, a.Cwd)
		if err != nil {
			return nil, err
		}
		if len(list) == 0 {
			return nil, errors.New("no earlier session in this directory")
		}
		return a, a.Open(list[0].Path)
	}
	if err := a.SetModel(opts.Provider, a.defaultModel()); err != nil {
		return nil, err
	}
	return a, a.NewSession()
}

func (a *App) defaultModel() string {
	if a.opts.Model != "" {
		return a.opts.Model
	}
	if a.opts.Provider != "" && a.opts.Provider != a.Settings.Provider {
		return "" // the configured model belongs to another provider
	}
	return a.Settings.Model
}

func (a *App) loadTools(ctx context.Context) error {
	names := a.opts.Tools
	if names == nil {
		names = a.Settings.Tools
	}
	if names == nil {
		names = tools.DefaultNames
	}
	if a.opts.NoTools {
		names = nil
	}
	builtin := tools.Builtin(a.Cwd)
	seen := map[string]bool{}
	var list []tools.Tool
	for _, n := range names {
		t, known := builtin[n]
		if !known {
			return fmt.Errorf("unknown tool %q (available: read, bash, edit, write, grep, find, ls)", n)
		}
		if !seen[n] {
			seen[n] = true
			list = append(list, t)
		}
	}
	// Executables are only picked up from the user's own directory or from the
	// command line. A cloned repository cannot make them run by existing.
	var progs []string
	if !a.opts.NoTools && a.opts.Tools == nil {
		progs, _ = filepath.Glob(filepath.Join(a.Dir, "tools", "*"))
	}
	auto := len(progs)
	for _, p := range a.opts.ExternalTools {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		progs = append(progs, abs)
	}
	for i, p := range progs {
		if st, err := os.Stat(p); i < auto && (err != nil || st.IsDir() || st.Mode()&0o111 == 0) {
			continue
		}
		t, err := tools.External(ctx, a.Cwd, p)
		if err == nil && seen[t.Name] {
			err = fmt.Errorf("%s: a tool named %q already exists", p, t.Name)
		}
		if err != nil {
			if i >= auto {
				return err
			}
			a.Warnings = append(a.Warnings, err.Error())
			continue
		}
		seen[t.Name] = true
		list = append(list, t)
	}
	a.Agent.Tools = list
	specs := make([]llm.ToolSpec, len(list))
	for i, t := range list {
		specs[i] = t.ToolSpec
	}
	data, err := json.Marshal(specs)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	a.toolsHash = hex.EncodeToString(sum[:8])
	return nil
}

// SystemPrompt builds the system prompt for a new session.
func (a *App) SystemPrompt() (string, error) {
	in := config.PromptInput{Cwd: a.Cwd, Context: a.Context, Skills: a.Skills, Override: a.opts.SystemPrompt}
	for _, t := range a.Agent.Tools {
		in.Tools = append(in.Tools, t.Name)
	}
	var err error
	if in.Override == "" {
		if in.Override, err = readOptional(filepath.Join(a.Dir, "SYSTEM.md")); err != nil {
			return "", err
		}
	}
	if in.Append, err = readOptional(filepath.Join(a.Dir, "APPEND_SYSTEM.md")); err != nil {
		return "", err
	}
	in.Append = strings.TrimSpace(in.Append + "\n\n" + a.opts.AppendSystemPrompt)
	return config.SystemPrompt(in), nil
}

func readOptional(p string) (string, error) {
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

// SetModel switches provider and model. The conversation carries over.
func (a *App) SetModel(provider, ref string) error {
	p, m, err := a.Settings.Resolve(provider, ref)
	if err != nil {
		return err
	}
	a.Agent.Provider, a.Agent.Model = p, m
	return nil
}

// ModelRef names the current model as provider/model.
func (a *App) ModelRef() string { return a.Agent.Provider.Name() + "/" + a.Agent.Model.ID }

// NewSession starts an empty conversation.
func (a *App) NewSession() error {
	sys, err := a.SystemPrompt()
	if err != nil {
		return err
	}
	a.Session = session.New(a.sessions, a.Cwd)
	a.Agent.System, a.Agent.Messages = sys, nil
	return a.Session.AppendSystem(sys, a.toolsHash)
}

// Open loads a stored session and continues at its last entry.
func (a *App) Open(path string) error {
	s, err := session.Open(path)
	if err != nil {
		return err
	}
	// Return to the model of the conversation unless one was asked for.
	provider, ref := a.opts.Provider, a.defaultModel()
	if a.opts.Model == "" && a.opts.Provider == "" {
		for _, e := range s.Branch() {
			if e.Message != nil && e.Message.Role == llm.Assistant && e.Message.Provider != "" {
				if _, known := a.Settings.Providers[e.Message.Provider]; known {
					provider, ref = e.Message.Provider, e.Message.Model
				}
			}
		}
	}
	if err := a.SetModel(provider, ref); err != nil {
		return err
	}
	if s.Skipped > 0 {
		a.Warnings = append(a.Warnings, fmt.Sprintf("%d unreadable lines in the session file were skipped", s.Skipped))
	}
	if s.Header.Cwd != a.Cwd {
		a.Warnings = append(a.Warnings, "this session was recorded in "+s.Header.Cwd)
	}
	a.Session = s
	return a.Sync()
}

// Sync rebuilds the agent's history from the session's current leaf. The
// recorded system prompt is reused as long as the tools are the same, which
// keeps the provider's cache and signed thinking valid.
func (a *App) Sync() error {
	c := a.Session.Context()
	if c.System == "" || c.ToolsHash != a.toolsHash {
		sys, err := a.SystemPrompt()
		if err != nil {
			return err
		}
		if err := a.Session.AppendSystem(sys, a.toolsHash); err != nil {
			return err
		}
		c = a.Session.Context()
	}
	a.Agent.System, a.Agent.Messages = c.System, c.Messages
	return nil
}

// GoTo moves to an earlier entry; what follows becomes another branch.
func (a *App) GoTo(id string) error {
	a.Session.Leaf = id
	return a.Sync()
}

// Expand turns /skill:name and /template input into the text to send. handled
// is false when input is not one of those.
func (a *App) Expand(input string) (text string, handled bool, err error) {
	name, args, _ := strings.Cut(strings.TrimPrefix(input, "/"), " ")
	args = strings.TrimSpace(args)
	if s, isSkill := strings.CutPrefix(name, "skill:"); isSkill {
		for _, sk := range a.Skills {
			if sk.Name == s {
				t, err := config.SkillPrompt(sk, args)
				return t, true, err
			}
		}
		return "", true, fmt.Errorf("unknown skill %q", s)
	}
	for _, p := range a.Prompts {
		if p.Name == name {
			return p.Expand(args), true, nil
		}
	}
	return "", false, nil
}

// FileMessage builds a user message from @file arguments and text.
func FileMessage(files []string, text string) (llm.Message, error) {
	m := llm.Message{Role: llm.User}
	var parts []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return m, err
		}
		img, isImage, err := tools.ImageBlock(data)
		if err != nil {
			return m, fmt.Errorf("%s: %w", f, err)
		}
		if isImage {
			m.Content = append(m.Content, llm.Text("Image "+f), img)
			continue
		}
		if !utf8.Valid(data) {
			return m, fmt.Errorf("%s is neither UTF-8 text nor a supported image", f)
		}
		parts = append(parts, fmt.Sprintf("<file path=%q>\n%s\n</file>", f, strings.TrimRight(string(data), "\n")))
	}
	if text != "" {
		parts = append(parts, text)
	}
	if len(parts) > 0 {
		m.Content = append(m.Content, llm.Text(strings.Join(parts, "\n\n")))
	}
	return m, nil
}
