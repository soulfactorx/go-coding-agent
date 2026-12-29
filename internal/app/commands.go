package app

import (
	"errors"
	"fmt"
	"strings"

	"github.com/soulfactorx/go-coding-agent/internal/config"
	"github.com/soulfactorx/go-coding-agent/internal/term"
	"github.com/soulfactorx/go-coding-agent/llm"
	"github.com/soulfactorx/go-coding-agent/session"
)

type command struct {
	name, help string
	whileBusy  bool
	run        func(u *ui, args string) error
}

var commands []command

func init() { // assigned here because /help refers to the list
	commands = []command{
		{"help", "show commands and keys", true, (*ui).cmdHelp},
		{"model", "choose a model, or /model provider/id", false, (*ui).cmdModel},
		{"thinking", "set the thinking level: " + strings.Join(config.Efforts, ", "), false, (*ui).cmdThinking},
		{"new", "start a new session", false, (*ui).cmdNew},
		{"resume", "open an earlier session from this directory", false, (*ui).cmdResume},
		{"tree", "go back to an earlier point, or to another branch", false, (*ui).cmdTree},
		{"compact", "summarize the conversation to free context, with optional instructions", false, (*ui).cmdCompact},
		{"name", "name this session", false, (*ui).cmdName},
		{"session", "show session file, usage and system prompt size", false, (*ui).cmdSession},
		{"quit", "exit", true, func(u *ui, _ string) error { u.quit = true; return nil }},
	}
}

func findCommand(name string) *command {
	for i := range commands {
		if commands[i].name == name {
			return &commands[i]
		}
	}
	return nil
}

func (u *ui) cmdHelp(string) error {
	for _, c := range commands {
		u.print(fmt.Sprintf("  /%-10s %s", c.name, c.help))
	}
	for _, s := range u.Skills {
		u.print("  /skill:" + term.Clean(s.Name+"  "+s.Description))
	}
	for _, p := range u.Prompts {
		u.print("  /" + term.Clean(p.Name+"  "+p.Description))
	}
	u.print(`  !command    run a command and share the output with the model (!! keeps it private)
  @ then Tab  complete a file path

  Enter       send; while the agent works, deliver after the current step
  Alt+Enter   while the agent works, deliver when it is done
  Ctrl+J      new line (also \ then Enter)
  Esc         stop the agent
  Shift+Tab   next thinking level       Ctrl+L  choose a model
  Ctrl+O      complete tool output      Ctrl+T  show or hide thinking
  Ctrl+C      clear the input; twice to exit
`)
	return nil
}

func (u *ui) cmdModel(args string) error {
	if args == "" {
		u.pickModel()
		return nil
	}
	return u.SetModel("", args)
}

func (u *ui) pickModel() {
	var items []item
	for _, ref := range u.Settings.ModelRefs() {
		items = append(items, item{ref, func() {
			if err := u.SetModel("", ref); err != nil {
				u.notice(term.Red, "Error: %v", err)
			}
		}})
	}
	u.picker = newPicker("Model", items)
}

func (u *ui) cmdThinking(args string) error {
	if args == "" {
		var items []item
		for _, e := range config.Efforts {
			items = append(items, item{e, func() { u.Agent.Effort = e }})
		}
		u.picker = newPicker("Thinking level", items)
		return nil
	}
	if !config.ValidEffort(args) {
		return fmt.Errorf("unknown thinking level %q", args)
	}
	u.Agent.Effort = args
	return nil
}

func (u *ui) cmdNew(string) error {
	if err := u.NewSession(); err != nil {
		return err
	}
	u.usage, u.cost = llm.Usage{}, 0
	u.print(term.Dim + strings.Repeat("═", min(40, u.screen.Width)) + "\nNew session" + term.Reset)
	return nil
}

func (u *ui) cmdResume(string) error {
	if u.sessions == "" {
		return errors.New("sessions are off (--no-session)")
	}
	list, err := session.List(u.sessions, u.Cwd)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return errors.New("no earlier session in this directory")
	}
	var items []item
	for _, s := range list {
		items = append(items, item{recent(s) + "  " + oneLine(s.Title), func() {
			if err := u.Open(s.Path); err != nil {
				u.notice(term.Red, "Error: %v", err)
				return
			}
			u.jumped("Resumed session")
		}})
	}
	u.picker = newPicker("Resume", items)
	return nil
}

func (u *ui) jumped(what string) {
	u.print(term.Dim + strings.Repeat("═", min(40, u.screen.Width)) + "\n" + what + term.Reset)
	u.warnings()
	u.replay()
}

func oneLine(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > 200 {
		r = r[:200]
	}
	return string(r)
}

// cmdTree lists every user message, which can be edited and sent again, and
// the end of every branch.
func (u *ui) cmdTree(string) error {
	children := map[string][]session.Entry{}
	for _, e := range u.Session.Entries {
		if e.Type != session.TypeName {
			children[e.ParentID] = append(children[e.ParentID], e)
		}
	}
	current := map[string]bool{}
	for _, e := range u.Session.Branch() {
		current[e.ID] = true
	}
	var items []item
	sel := 0
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		for { // iterate along a branch, recurse only where it forks
			kids := children[id]
			if len(kids) == 0 {
				return
			}
			if len(kids) > 1 {
				depth++
			}
			for i, e := range kids {
				u.treeItem(e, depth, current[e.ID], len(children[e.ID]) == 0, &items)
				if e.ID == u.Session.Leaf {
					sel = len(items) - 1
				}
				if i < len(kids)-1 {
					walk(e.ID, depth)
				}
			}
			id = kids[len(kids)-1].ID
		}
	}
	walk("", 0)
	if len(items) == 0 {
		return errors.New("the session is empty")
	}
	u.picker = newPicker("Go to (user messages reopen in the editor)", items)
	u.picker.sel = max(0, sel)
	return nil
}

func (u *ui) treeItem(e session.Entry, depth int, onBranch, tip bool, items *[]item) {
	mark := "  "
	if onBranch {
		mark = "• "
	}
	prefix := strings.Repeat("  ", depth) + mark
	jump := func(id, draft string) func() {
		return func() {
			if err := u.GoTo(id); err != nil {
				u.notice(term.Red, "Error: %v", err)
				return
			}
			u.jumped("Moved to an earlier point")
			if draft != "" {
				u.editor.Set(draft)
			}
		}
	}
	text := ""
	if e.Message != nil {
		text = e.Message.PlainText()
	}
	switch {
	case e.Message != nil && e.Message.Role == llm.User && strings.TrimSpace(text) != "":
		*items = append(*items, item{prefix + "you: " + oneLine(text), jump(e.ParentID, text)})
	case tip && e.Message != nil && e.Message.Role == llm.Assistant:
		*items = append(*items, item{prefix + "end: " + oneLine(text), jump(e.ID, "")})
	case tip && e.Type == session.TypeCompaction:
		*items = append(*items, item{prefix + "end: (compacted) " + oneLine(e.Summary), jump(e.ID, "")})
	case tip && e.Message != nil:
		*items = append(*items, item{prefix + "end: (tool results)", jump(e.ID, "")})
	}
}

func (u *ui) cmdCompact(args string) error {
	ctx := u.begin("Compacting")
	go func() { u.events <- runDone{u.Agent.Compact(ctx, args)} }()
	return nil
}

func (u *ui) cmdName(args string) error {
	if args == "" {
		return errors.New("usage: /name <text>")
	}
	return u.Session.SetName(args)
}

func (u *ui) cmdSession(string) error {
	path := u.Session.Path
	if path == "" {
		path = "(not saved)"
	}
	u.print("  File      " + path)
	if u.Session.Name != "" {
		u.print("  Name      " + term.Clean(u.Session.Name))
	}
	us := u.usage
	u.print(fmt.Sprintf("  Messages  %d in context, %d tokens", len(u.Agent.Messages), u.Agent.ContextTokens()))
	u.print(fmt.Sprintf("  Usage     input %d, cache read %d, cache write %d, output %d", us.Input, us.CacheRead, us.CacheWrite, us.Output))
	u.print(fmt.Sprintf("  Cost      $%.4f (estimate)", u.cost))
	u.print(fmt.Sprintf("  System    %d characters\n", len([]rune(u.Agent.System))))
	return nil
}
