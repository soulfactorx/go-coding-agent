// Command gca is a minimal coding agent for the terminal.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/soulfactorx/go-coding-agent/internal/app"
	"github.com/soulfactorx/go-coding-agent/internal/term"
)

var version = "dev"

const usage = `gca - a minimal coding agent for the terminal

Usage:
  gca [flags] [@file ...] [prompt ...]     interactive session
  gca -p [flags] [@file ...] [prompt ...]  answer once and exit; reads stdin too

Flags:
`

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	err := run()
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, context.Canceled):
		os.Exit(130)
	default:
		fmt.Fprintln(os.Stderr, "gca:", err)
		os.Exit(1)
	}
}

func run() error {
	var o app.Options
	var print, asJSON, showPrompt, showVersion bool
	var toolList string
	var external list
	fs := flag.NewFlagSet("gca", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	fs.BoolVar(&print, "p", false, "print the answer and exit")
	fs.BoolVar(&asJSON, "json", false, "with -p, write every event as a line of JSON")
	fs.StringVar(&o.Provider, "provider", "", "provider `name` (anthropic, openai, openrouter, ollama, or one from settings.json)")
	fs.StringVar(&o.Model, "model", "", "`model`, optionally as provider/model")
	fs.StringVar(&o.Effort, "thinking", "", "thinking `level`: low, medium, high, xhigh or max (default: the provider's)")
	fs.StringVar(&toolList, "tools", "", "comma-separated built-in `tools`: read, bash, edit, write, grep, find, ls (default read,bash,edit,write)")
	fs.BoolVar(&o.NoTools, "no-tools", false, "disable all tools except those given with --tool")
	fs.Var(&external, "tool", "load an `executable` as an additional tool (repeatable)")
	fs.BoolVar(&o.Continue, "c", false, "continue the most recent session in this directory")
	fs.StringVar(&o.Session, "session", "", "open the session `file`")
	fs.BoolVar(&o.NoSession, "no-session", false, "do not save the session")
	fs.StringVar(&o.SystemPrompt, "system-prompt", "", "replace the base system prompt with `text`")
	fs.StringVar(&o.AppendSystemPrompt, "append-system-prompt", "", "add `text` to the system prompt")
	fs.BoolVar(&o.NoContextFiles, "no-context-files", false, "ignore AGENTS.md and CLAUDE.md")
	fs.BoolVar(&showPrompt, "show-system-prompt", false, "print the system prompt and exit")
	fs.BoolVar(&showVersion, "version", false, "print the version and exit")
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		os.Exit(2) // the flag package has already explained the problem
	}
	if showVersion {
		fmt.Println("gca", version)
		return nil
	}
	if toolList != "" {
		for _, t := range strings.Split(toolList, ",") {
			o.Tools = append(o.Tools, strings.TrimSpace(t))
		}
	}
	o.ExternalTools = external
	if o.Continue && o.Session != "" {
		return errors.New("use either -c or --session")
	}
	if o.Continue && o.NoSession {
		return errors.New("-c and --no-session cannot be combined")
	}

	var files, words []string
	for _, a := range fs.Args() {
		if f, isFile := strings.CutPrefix(a, "@"); isFile && len(words) == 0 && f != "" {
			files = append(files, f)
		} else {
			words = append(words, a)
		}
	}
	text := strings.Join(words, " ")

	if asJSON {
		print = true
	}
	stdinTTY := term.IsTerminal(os.Stdin)
	if !print && !showPrompt && (!stdinTTY || !term.IsTerminal(os.Stdout)) {
		print = true
	}
	if print && !stdinTTY && !showPrompt {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		if in := strings.TrimSpace(string(data)); in != "" {
			text = strings.TrimSpace(in + "\n\n" + text)
		}
	}

	ctx := context.Background()
	if print {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	if showPrompt {
		p, err := app.SystemPromptFor(ctx, o)
		if err != nil {
			return err
		}
		fmt.Print(p)
		return nil
	}
	a, err := app.New(ctx, o)
	if err != nil {
		return err
	}
	if strings.HasPrefix(text, "/") && len(files) == 0 {
		expanded, handled, err := a.Expand(text)
		if err != nil {
			return err
		}
		if handled {
			text = expanded
		}
	}
	msg, err := app.FileMessage(files, text)
	if err != nil {
		return err
	}
	if !print {
		return a.Interactive(ctx, msg)
	}
	if len(msg.Content) == 0 {
		return errors.New("no prompt given")
	}
	return a.Print(ctx, msg, asJSON, os.Stdout, os.Stderr)
}
