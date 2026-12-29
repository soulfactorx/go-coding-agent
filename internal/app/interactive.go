package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/soulfactorx/go-coding-agent/agent"
	"github.com/soulfactorx/go-coding-agent/internal/config"
	"github.com/soulfactorx/go-coding-agent/internal/term"
	"github.com/soulfactorx/go-coding-agent/llm"
	"github.com/soulfactorx/go-coding-agent/session"
	"github.com/soulfactorx/go-coding-agent/tools"
)

// ui is the interactive front end. Everything except the agent itself runs on
// one goroutine, which owns all fields.
type ui struct {
	*App
	ctx    context.Context
	screen *term.Screen
	editor *term.Editor
	picker *picker
	events chan any // agent.Event, runDone or shellDone

	commit []string // finished rows waiting to be printed
	gapped bool     // the last printed row is blank

	busy      bool
	cancel    context.CancelFunc
	since     time.Time
	status    string
	queued    []string // texts waiting in the agent's queues
	usage     llm.Usage
	cost      float64
	tokens    int  // context size
	expand    bool // show complete tool output
	thinking  bool // show reasoning
	lastCtrlC time.Time
	quit      bool

	// Streaming state.
	kind    string // block type being streamed
	partial string // incomplete last line
	blank   bool   // the current block has printed nothing yet
	md      term.Markdown
	tool    string // running tool, as shown
	output  string // recent output of the running tool
	args    int    // bytes of tool arguments received
}

type runDone struct{ err error }

type shellDone struct {
	command string
	result  tools.Result
	share   bool
}

// Interactive runs the terminal UI until the user quits.
func (a *App) Interactive(ctx context.Context, first llm.Message) (err error) {
	restore, err := term.MakeRaw(os.Stdin)
	if err != nil {
		return err
	}
	fmt.Print("\x1b[?2004h") // bracketed paste
	defer func() {
		p := recover()
		fmt.Print("\x1b[?2004l\x1b[?25h\r\n")
		restore()
		if p != nil {
			err = fmt.Errorf("internal error: %v\n%s", p, debug.Stack())
		}
	}()

	w, h := term.Size(os.Stdout)
	u := &ui{App: a, ctx: ctx, editor: term.NewEditor(), events: make(chan any, 256), thinking: true,
		screen: &term.Screen{W: os.Stdout, Width: w, Height: h}}
	a.Agent.Emit = func(e agent.Event) { u.events <- e }

	resize := make(chan os.Signal, 1)
	term.NotifyResize(resize)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
	keys := term.ReadKeys(os.Stdin)

	u.header()
	u.replay()
	if len(first.Content) > 0 {
		u.start(first)
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	u.draw()
	for !u.quit {
		select {
		case k, open := <-keys:
			if !open {
				u.quit = true
				break
			}
			u.key(k)
			for n := len(keys); n > 0; n-- { // coalesce typing bursts
				if k, open := <-keys; open {
					u.key(k)
				}
			}
		case e := <-u.events:
			u.event(e)
			for n := len(u.events); n > 0; n-- {
				u.event(<-u.events)
			}
		case <-tick.C:
			if !u.busy {
				continue
			}
		case <-resize:
			w, h := term.Size(os.Stdout)
			u.screen.Resize(w, h)
		case <-stop:
			u.quit = true
		}
		u.draw()
	}
	// Let a running turn record its results before the process exits.
	if u.busy {
		u.cancel()
		deadline := time.After(3 * time.Second)
		for u.busy {
			select {
			case e := <-u.events:
				u.event(e)
			case <-deadline:
				u.busy = false
			}
		}
	}
	u.screen.Draw(u.commit, []string{""}, 0, 0)
	return nil
}

// ---- output ----

// print adds finished text to the scrollback.
func (u *ui) print(s string) {
	u.commit = append(u.commit, term.Wrap(s, u.screen.Width)...)
	u.gapped = false
}

// gap separates blocks with one blank row.
func (u *ui) gap() {
	if !u.gapped {
		u.commit = append(u.commit, "")
	}
	u.gapped = true
}

func (u *ui) notice(style, format string, args ...any) {
	u.print(style + term.Clean(fmt.Sprintf(format, args...)) + term.Reset)
}

func (u *ui) header() {
	u.print(term.Bold + "gca" + term.Reset + term.Dim + "  " + u.ModelRef() + "  /help for commands" + term.Reset)
	var loaded []string
	for _, c := range u.Context {
		loaded = append(loaded, c.Path)
	}
	for _, s := range u.Skills {
		loaded = append(loaded, "skill:"+s.Name)
	}
	for _, p := range u.Prompts {
		loaded = append(loaded, "/"+p.Name)
	}
	for _, t := range u.Agent.Tools {
		if _, builtin := tools.Builtin(u.Cwd)[t.Name]; !builtin {
			loaded = append(loaded, "tool:"+t.Name)
		}
	}
	if len(loaded) > 0 {
		u.notice(term.Dim, "Loaded: %s", strings.Join(loaded, ", "))
	}
	u.warnings()
	u.gap()
}

func (u *ui) warnings() {
	for _, w := range u.Warnings {
		u.notice(term.Yellow, "Warning: %s", w)
	}
	u.Warnings = nil
}

// replay prints the conversation at the current point of the session.
func (u *ui) replay() {
	u.usage, u.cost = u.Session.Usage(), 0
	for _, e := range u.Session.Entries {
		if m := e.Message; m != nil && m.Usage != nil {
			u.cost += u.modelOf(*m).Cost(*m.Usage)
		}
	}
	calls := map[string]llm.Block{}
	for _, m := range u.Agent.Messages {
		if m.Role == llm.User {
			u.showUser(m)
		}
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockText:
				if m.Role == llm.Assistant {
					u.showMarkdown(b.Text)
				}
			case llm.BlockToolUse:
				calls[b.ID] = b
			case llm.BlockToolResult:
				c := calls[b.ToolUseID]
				u.showTool(c, tools.Result{Content: b.Content}.Text(), b.IsError)
			}
		}
	}
}

func (u *ui) modelOf(m llm.Message) llm.Model {
	for _, c := range u.Settings.Providers[m.Provider].Models {
		if c.ID == m.Model {
			return c
		}
	}
	return llm.Model{}
}

func (u *ui) showUser(m llm.Message) {
	t := m.PlainText()
	for _, b := range m.Content {
		if b.Type == llm.BlockImage {
			t += "\n[image]"
		}
	}
	if t = strings.TrimSpace(t); t == "" {
		return
	}
	if lines := strings.Split(t, "\n"); len(lines) > 30 && !u.expand {
		t = strings.Join(lines[:30], "\n") + fmt.Sprintf("\n… %d more lines", len(lines)-30)
	}
	u.gap()
	for _, l := range term.Wrap(term.Clean(t), u.screen.Width-2) {
		u.print(term.Blue + "┃ " + term.Reset + l)
	}
	u.gap()
}

func (u *ui) showMarkdown(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	var md term.Markdown
	for _, l := range strings.Split(strings.TrimSpace(term.Clean(s)), "\n") {
		u.print(md.Line(l))
	}
	u.gap()
}

// describe summarizes a tool call on one line.
func describe(b llm.Block) string {
	var in struct {
		Path, Command, Pattern string
		Offset, Limit          int
	}
	_ = unmarshalLoose(b.Input, &in)
	s := in.Path
	switch {
	case b.Name == "bash":
		s = "$ " + in.Command
	case in.Pattern != "":
		s = in.Pattern + " " + in.Path
	case in.Offset > 0 || in.Limit > 0:
		s += fmt.Sprintf(" (from line %d)", max(in.Offset, 1))
	}
	if s == "" {
		s = string(b.Input)
	}
	if b.Name == "bash" {
		return s
	}
	return b.Name + " " + s
}

func (u *ui) showTool(b llm.Block, out string, isErr bool) {
	color := term.Green
	if isErr {
		color = term.Red
	}
	head := strings.TrimSpace(term.Clean(describe(b)))
	if lines := strings.Split(head, "\n"); len(lines) > 6 && !u.expand {
		head = strings.Join(lines[:6], "\n") + "\n…"
	}
	u.print(color + "● " + term.Reset + term.Bold + head + term.Reset)
	lines := strings.Split(strings.TrimRight(term.Clean(out), "\n"), "\n")
	limit := 10
	if b.Name == "read" && !isErr {
		limit = 0
	} else if b.Name == "edit" {
		limit = 60
	}
	hidden := 0
	if !u.expand && len(lines) > limit {
		hidden = len(lines) - limit
		if b.Name == "bash" { // the end of command output matters most
			lines = lines[hidden:]
		} else {
			lines = lines[:limit]
		}
	}
	if hidden > 0 && b.Name == "bash" {
		u.print(term.Dim + fmt.Sprintf("  … %d earlier lines", hidden) + term.Reset)
	}
	for _, l := range lines {
		style := term.Dim
		if b.Name == "edit" && !isErr {
			if strings.HasPrefix(l, "+") {
				style = term.Green
			} else if strings.HasPrefix(l, "-") {
				style = term.Red
			}
		}
		for _, row := range term.Wrap(style+l+term.Reset, u.screen.Width-2) {
			u.print("  " + row)
		}
	}
	if hidden > 0 && b.Name == "read" {
		u.print(term.Dim + fmt.Sprintf("  %d lines", hidden) + term.Reset)
	} else if hidden > 0 && b.Name != "bash" {
		u.print(term.Dim + fmt.Sprintf("  … %d more lines", hidden) + term.Reset)
	}
	u.gap()
}

// ---- streaming ----

func (u *ui) styled(l string) string {
	if u.kind == llm.BlockThinking {
		return term.Dim + term.Italic + l + term.Reset
	}
	return u.md.Line(l)
}

func (u *ui) stream(d llm.Delta) {
	if d.Start || d.Kind != u.kind {
		u.endBlock()
		u.kind, u.blank, u.md, u.args = d.Kind, true, term.Markdown{}, 0
	}
	switch {
	case d.Kind == llm.BlockToolUse:
		u.args += len(d.Text)
		u.status = "Preparing " + term.Clean(d.Name)
		if u.args > 2000 {
			u.status += fmt.Sprintf(" (%d KB)", u.args/1000)
		}
		return
	case d.Kind == llm.BlockThinking:
		u.status = "Thinking"
		if !u.thinking {
			return
		}
	default:
		u.status = "Writing"
	}
	u.partial += d.Text
	for {
		l, rest, found := strings.Cut(u.partial, "\n")
		if !found {
			return
		}
		u.partial = rest
		if u.blank && strings.TrimSpace(l) == "" {
			continue
		}
		u.blank = false
		u.print(u.styled(term.Clean(l)))
	}
}

func (u *ui) endBlock() {
	if strings.TrimSpace(u.partial) != "" {
		u.print(u.styled(term.Clean(u.partial)))
		u.blank = false
	}
	if u.kind != "" && u.kind != llm.BlockToolUse && !u.blank {
		u.gap()
	}
	u.kind, u.partial, u.blank = "", "", true
}

func (u *ui) event(e any) {
	switch e := e.(type) {
	case agent.Event:
		u.agentEvent(e)
	case runDone:
		u.finishRun(e.err)
	case shellDone:
		u.busy, u.tool, u.output = false, "", ""
		u.showTool(llm.Block{Name: "bash", Input: jsonObject("command", e.command)}, e.result.Text(), e.result.IsError)
		if e.share {
			m := llm.UserText("I ran a command myself:\n\n$ " + e.command + "\n" + e.result.Text())
			u.Agent.Messages = append(u.Agent.Messages, m)
			if err := u.Session.AppendMessage(m); err != nil {
				u.notice(term.Red, "Error: %v", err)
			}
		}
	}
}

func (u *ui) agentEvent(e agent.Event) {
	switch e.Type {
	case agent.EventUser:
		u.showUser(*e.Message)
		if t := e.Message.PlainText(); len(u.queued) > 0 {
			for i, q := range u.queued {
				if q == t {
					u.queued = append(u.queued[:i:i], u.queued[i+1:]...)
					break
				}
			}
		}
		u.status = "Waiting for " + u.Agent.Model.ID
	case agent.EventDelta:
		u.stream(*e.Delta)
	case agent.EventAssistant:
		u.endBlock()
		u.account(e.Message.Usage)
		if e.Message.Usage != nil {
			u.tokens = e.Message.Usage.Total()
		}
	case agent.EventToolStart:
		u.endBlock()
		u.tool, u.output = describe(*e.Tool), ""
		u.status = "Running " + term.Clean(e.Tool.Name)
	case agent.EventToolUpdate:
		u.output = e.Output
	case agent.EventToolEnd:
		u.tool, u.output = "", ""
		u.showTool(*e.Tool, e.Output, e.IsError)
		u.status = "Waiting for " + u.Agent.Model.ID
	case agent.EventRetry:
		u.endBlock()
		u.notice(term.Yellow, "%s", e.Text)
		u.status = "Retrying"
	case agent.EventCompacting:
		u.status = "Compacting"
	case agent.EventCompacted:
		u.account(e.Message.Usage)
		u.print(term.Yellow + "Conversation compacted. Summary:" + term.Reset)
		u.showMarkdown(e.Text)
	case agent.EventNotice:
		u.notice(term.Yellow, "%s", e.Text)
	}
}

func (u *ui) account(us *llm.Usage) {
	if us != nil {
		u.usage.Add(*us)
		u.cost += u.Agent.Model.Cost(*us)
	}
}

// ---- running ----

func (u *ui) begin(status string) context.Context {
	ctx, cancel := context.WithCancel(u.ctx)
	u.busy, u.cancel, u.since, u.status = true, cancel, time.Now(), status
	return ctx
}

func (u *ui) start(m llm.Message) {
	ctx := u.begin("Waiting for " + u.Agent.Model.ID)
	go func() { u.events <- runDone{u.Agent.Run(ctx, m)} }()
}

func (u *ui) finishRun(err error) {
	u.cancel()
	u.endBlock()
	u.busy, u.tool, u.output = false, "", ""
	switch {
	case err == nil:
	case errors.Is(err, context.Canceled):
		u.notice(term.Yellow, "Aborted.")
	case errors.Is(err, agent.ErrRefused):
		u.notice(term.Yellow, "The model declined this request. Use /tree to go back and rephrase it.")
	default:
		u.notice(term.Red, "Error: %v", err)
	}
	// Whatever was not delivered goes back to the editor.
	left := u.Agent.Dequeue()
	u.queued = nil
	if len(left) == 0 {
		return
	}
	if err == nil && !u.quit { // queued just as the run ended
		var m llm.Message
		m.Role = llm.User
		for _, l := range left {
			m.Content = append(m.Content, l.Content...)
		}
		u.start(m)
		return
	}
	var texts []string
	for _, m := range left {
		texts = append(texts, m.PlainText())
	}
	if cur := u.editor.String(); cur != "" {
		texts = append(texts, cur)
	}
	u.editor.Set(strings.Join(texts, "\n\n"))
}

func (u *ui) shell(command string, share bool) {
	ctx := u.begin("Running")
	u.tool = "$ " + command
	go func() {
		r := tools.Shell(ctx, u.Cwd, command, 0, func(s string) {
			u.events <- agent.Event{Type: agent.EventToolUpdate, Output: s}
		})
		u.events <- shellDone{command, r, share}
	}()
}

// ---- input ----

func (u *ui) key(k term.Key) {
	if k.Name != "ctrl+c" {
		u.lastCtrlC = time.Time{}
	}
	if u.picker != nil {
		if u.picker.key(k) {
			u.picker = nil
		}
		return
	}
	switch k.Name {
	case "ctrl+c":
		switch {
		case u.editor.String() != "":
			u.editor.Set("")
		case time.Since(u.lastCtrlC) < 2*time.Second:
			u.quit = true
		case u.busy:
			u.cancel()
		}
		u.lastCtrlC = time.Now()
	case "ctrl+d":
		if u.editor.String() == "" {
			u.quit = true
			return
		}
		u.editor.Handle(k)
	case "esc":
		if u.busy {
			u.cancel()
		}
	case "enter":
		if strings.HasSuffix(u.editor.BeforeCursor(), "\\") {
			u.editor.DeleteBefore(1)
			u.editor.Insert("\n")
			return
		}
		u.submit(false)
	case "alt+enter":
		u.submit(true)
	case "tab":
		u.complete()
	case "shift+tab":
		if !u.busy {
			u.cycleEffort()
		}
	case "ctrl+l":
		if !u.busy {
			u.pickModel()
		}
	case "ctrl+o":
		u.expand = !u.expand
		u.notice(term.Dim, "Tool output: %s", map[bool]string{true: "complete", false: "shortened"}[u.expand])
	case "ctrl+t":
		u.thinking = !u.thinking
		u.notice(term.Dim, "Thinking: %s", map[bool]string{true: "shown", false: "hidden"}[u.thinking])
	default:
		u.editor.Handle(k)
	}
}

func (u *ui) submit(followUp bool) {
	raw := u.editor.String()
	text := strings.TrimSpace(raw)
	if text == "" {
		return
	}
	clear := func() {
		u.editor.Remember(raw)
		u.editor.Set("")
	}
	if strings.HasPrefix(text, "!") {
		cmd := strings.TrimSpace(strings.TrimLeft(text, "!"))
		if u.busy {
			u.notice(term.Yellow, "Wait for the agent to finish, or press Esc, before running a command.")
			return
		}
		if cmd != "" {
			clear()
			u.shell(cmd, !strings.HasPrefix(text, "!!"))
		}
		return
	}
	if strings.HasPrefix(text, "/") {
		expanded, handled, err := u.Expand(text)
		if err != nil {
			u.notice(term.Red, "Error: %v", err)
			return
		}
		if !handled {
			name, args, _ := strings.Cut(text[1:], " ")
			if cmd := findCommand(name); cmd != nil {
				if u.busy && !cmd.whileBusy {
					u.notice(term.Yellow, "/%s is not available while the agent is working. Press Esc to stop it.", name)
					return
				}
				clear()
				if err := cmd.run(u, strings.TrimSpace(args)); err != nil {
					u.notice(term.Red, "Error: %v", err)
				}
				return
			}
			if !strings.Contains(name, "/") { // absolute paths are ordinary text
				u.notice(term.Red, "Unknown command /%s. See /help.", name)
				return
			}
			expanded = text
		}
		text = expanded
	}
	clear()
	m := llm.UserText(text)
	switch {
	case !u.busy:
		u.start(m)
	case followUp:
		u.Agent.FollowUp(m)
		u.queued = append(u.queued, text)
	default:
		u.Agent.Steer(m)
		u.queued = append(u.queued, text)
	}
}

// complete finishes a /command or an @path at the cursor.
func (u *ui) complete() {
	before := u.editor.BeforeCursor()
	var options []string
	word := before
	if strings.HasPrefix(before, "/") && !strings.ContainsAny(before, " \n") {
		for _, c := range commands {
			options = append(options, "/"+c.name)
		}
		for _, s := range u.Skills {
			options = append(options, "/skill:"+s.Name)
		}
		for _, p := range u.Prompts {
			options = append(options, "/"+p.Name)
		}
	} else {
		word = before[strings.LastIndexAny(before, " \n")+1:]
		if !strings.HasPrefix(word, "@") {
			return
		}
		ctx, cancel := context.WithTimeout(u.ctx, 2*time.Second)
		defer cancel()
		files, _ := tools.Files(ctx, u.Cwd)
		q := strings.ToLower(word[1:])
		for _, f := range files {
			if strings.Contains(strings.ToLower(f), q) {
				options = append(options, f)
			}
		}
		sort.SliceStable(options, func(i, j int) bool { return len(options[i]) < len(options[j]) })
		insert := func(f string) {
			u.editor.DeleteBefore(len([]rune(word)))
			u.editor.Insert(f + " ")
		}
		if len(options) == 1 {
			insert(options[0])
		} else if len(options) > 1 {
			items := make([]item, len(options))
			for i, f := range options {
				items[i] = item{label: f, choose: func() { insert(f) }}
			}
			u.picker = newPicker("Files", items)
		}
		return
	}
	var matches []string
	for _, o := range options {
		if strings.HasPrefix(o, word) {
			matches = append(matches, o)
		}
	}
	if len(matches) == 0 {
		return
	}
	common := matches[0]
	for _, m := range matches[1:] {
		for !strings.HasPrefix(m, common) {
			common = common[:len(common)-1]
		}
	}
	if len(matches) == 1 {
		common += " "
	} else if common == word {
		u.notice(term.Dim, "%s", strings.Join(matches, "  "))
	}
	u.editor.Insert(strings.TrimPrefix(common, word))
}

func (u *ui) cycleEffort() {
	next := config.Efforts[0]
	for i, e := range config.Efforts {
		if e == u.Agent.Effort {
			next = config.Efforts[(i+1)%len(config.Efforts)]
		}
	}
	u.Agent.Effort = next
}

// ---- drawing ----

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

func (u *ui) draw() {
	w := u.screen.Width
	var live []string
	fit := func(s string) { live = append(live, term.Truncate(s, w)) }

	if u.partial != "" && u.kind != llm.BlockToolUse {
		md := u.md // preview only; do not advance the real state
		line := term.Clean(u.partial)
		if u.kind == llm.BlockThinking {
			line = term.Dim + term.Italic + line + term.Reset
		} else {
			line = md.Line(line)
		}
		live = append(live, term.Wrap(line, w)...)
	}
	if u.tool != "" {
		first, _, more := strings.Cut(strings.TrimSpace(term.Clean(u.tool)), "\n")
		if more {
			first += " …"
		}
		fit(term.Yellow + "● " + term.Reset + term.Bold + first + term.Reset)
		if out := strings.TrimRight(term.Clean(u.output), "\n"); out != "" {
			lines := strings.Split(out, "\n")
			for _, l := range lines[max(0, len(lines)-5):] {
				fit("  " + term.Dim + l + term.Reset)
			}
		}
	}
	if u.busy {
		frame := spinner[int(time.Since(u.since)/(100*time.Millisecond))%len(spinner)]
		fit(fmt.Sprintf("%s%c %s %ds%s %sesc to stop%s", term.Yellow, frame, u.status, int(time.Since(u.since).Seconds()), term.Reset, term.Dim, term.Reset))
	}
	for _, q := range u.queued {
		fit(term.Dim + "queued: " + strings.ReplaceAll(term.Clean(q), "\n", " ") + term.Reset)
	}

	rule := term.Dim + strings.Repeat("─", w) + term.Reset
	live = append(live, rule)
	var row, col int
	if u.picker != nil {
		rows := u.picker.view(w, max(3, u.screen.Height-len(live)-5))
		row, col = len(live), min(w-1, term.Width(rows[0]))
		live = append(live, rows...)
	} else {
		rows, r, c := u.editor.View(w - 1)
		if limit := max(3, u.screen.Height/2); len(rows) > limit {
			from := min(max(0, r-limit/2), len(rows)-limit)
			rows, r = rows[from:from+limit], r-from
		}
		row, col = len(live)+r, c
		live = append(live, rows...)
	}
	live = append(live, rule)
	fit(term.Dim + u.footer() + term.Reset)

	u.screen.Draw(u.commit, live, row, col)
	u.commit = nil
}

func (u *ui) footer() string {
	cwd := u.Cwd
	if home, err := os.UserHomeDir(); err == nil {
		if r, err := filepath.Rel(home, cwd); err == nil && !strings.HasPrefix(r, "..") {
			cwd = filepath.Join("~", r)
		}
	}
	parts := []string{u.ModelRef()}
	if u.Agent.Effort != "" {
		parts = append(parts, u.Agent.Effort)
	}
	if !u.busy { // the agent goroutine owns its history while running
		u.tokens = u.Agent.ContextTokens()
	}
	used := short(u.tokens)
	if w := u.Agent.Model.ContextWindow; w > 0 {
		used = fmt.Sprintf("%.0f%% of %s", float64(u.tokens)*100/float64(w), short(w))
	}
	parts = append(parts, used)
	parts = append(parts, fmt.Sprintf("↑%s ↓%s", short(u.usage.Prompt()), short(u.usage.Output)))
	if u.cost > 0 {
		parts = append(parts, fmt.Sprintf("$%.3f", u.cost))
	}
	return strings.Join(append(parts, cwd), " · ")
}

func short(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	}
	return fmt.Sprint(n)
}

// recent returns when a session was last used, for lists.
func recent(i session.Info) string { return i.Modified.Format("01-02 15:04") }
