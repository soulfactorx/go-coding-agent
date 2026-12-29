// Package session stores conversations as append-only JSONL files.
//
// The first line is a header. Every other line is an entry with an id and the
// id of its parent, so a file holds a tree: going back to an earlier point and
// continuing from there adds a branch and never rewrites or loses anything.
package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/soulfactorx/go-coding-agent/agent"
	"github.com/soulfactorx/go-coding-agent/llm"
)

const Version = 1

// Entry types.
const (
	TypeHeader     = "session"
	TypeSystem     = "system"     // system prompt and tool set in effect from here on
	TypeMessage    = "message"    // one conversation message
	TypeCompaction = "compaction" // summary that replaces everything before it
	TypeName       = "name"       // display name of the session
)

// Entry is one line of a session file.
type Entry struct {
	Type     string    `json:"type"`
	ID       string    `json:"id"`
	ParentID string    `json:"parentId,omitempty"`
	Time     time.Time `json:"time"`

	Version int    `json:"version,omitempty"` // header
	Cwd     string `json:"cwd,omitempty"`     // header

	System    string `json:"system,omitempty"`    // system
	ToolsHash string `json:"toolsHash,omitempty"` // system

	Message *llm.Message `json:"message,omitempty"` // message

	Summary      string `json:"summary,omitempty"`      // compaction
	TokensBefore int    `json:"tokensBefore,omitempty"` // compaction

	Name string `json:"name,omitempty"` // name
}

// Session is an open session. Leaf is the entry the next one will attach to;
// set it to an earlier entry's ID to branch, or to "" to start over.
type Session struct {
	Path    string // empty for in-memory sessions
	Header  Entry
	Entries []Entry
	Leaf    string
	Name    string
	Skipped int // unreadable lines, e.g. after a crash mid-write

	index map[string]int
	saved bool
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// New starts a session for cwd. With an empty dir nothing is written to disk.
// The file is created with the first message, so unused sessions leave no trace.
func New(dir, cwd string) *Session {
	now := time.Now()
	s := &Session{index: map[string]int{}}
	s.Header = Entry{Type: TypeHeader, ID: newID(), Time: now, Version: Version, Cwd: cwd}
	if dir != "" {
		s.Path = filepath.Join(dir, dirFor(cwd), now.Format("20060102-150405")+"_"+s.Header.ID+".jsonl")
	}
	return s
}

func dirFor(cwd string) string {
	return strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.Trim(cwd, "/"))
}

// Open loads a session file.
func Open(path string) (*Session, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := &Session{Path: path, index: map[string]int{}, saved: true}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			if s.Header.ID == "" {
				return nil, fmt.Errorf("%s is not a session file", path)
			}
			s.Skipped++
			continue
		}
		if s.Header.ID == "" {
			if e.Type != TypeHeader || e.ID == "" {
				return nil, fmt.Errorf("%s is not a session file", path)
			}
			if e.Version > Version {
				return nil, fmt.Errorf("%s was written by a newer version", path)
			}
			s.Header = e
			continue
		}
		s.insert(e)
	}
	if s.Header.ID == "" {
		return nil, fmt.Errorf("%s is empty", path)
	}
	if n := len(data); n > 0 && data[n-1] != '\n' {
		// Finish a line torn by a crash so the next entry starts cleanly.
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = f.WriteString("\n")
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Session) insert(e Entry) {
	if e.Type == TypeName {
		s.Name = e.Name
		s.Entries = append(s.Entries, e)
		return
	}
	s.index[e.ID] = len(s.Entries)
	s.Entries = append(s.Entries, e)
	s.Leaf = e.ID
}

func (s *Session) append(e Entry) error {
	e.ID, e.Time = newID(), time.Now()
	if e.Type != TypeName {
		e.ParentID = s.Leaf
	}
	s.insert(e)
	if s.Path == "" {
		return nil
	}
	if !s.saved && e.Type != TypeMessage {
		return nil
	}
	pending := []Entry{e}
	flags := os.O_APPEND | os.O_WRONLY
	if !s.saved {
		if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
			return err
		}
		pending = append([]Entry{s.Header}, s.Entries...)
		flags |= os.O_CREATE | os.O_EXCL
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, p := range pending {
		if err := enc.Encode(p); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(s.Path, flags, 0o600)
	if err != nil {
		return fmt.Errorf("saving session: %w", err)
	}
	_, err = f.Write(buf.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("saving session: %w", err)
	}
	s.saved = true
	return nil
}

func (s *Session) AppendMessage(m llm.Message) error {
	return s.append(Entry{Type: TypeMessage, Message: &m})
}

func (s *Session) AppendCompaction(summary string, before int) error {
	return s.append(Entry{Type: TypeCompaction, Summary: summary, TokensBefore: before})
}

// AppendSystem records the system prompt in effect from here on. Thinking
// blocks before it are dropped when the context is rebuilt.
func (s *Session) AppendSystem(system, toolsHash string) error {
	return s.append(Entry{Type: TypeSystem, System: system, ToolsHash: toolsHash})
}

func (s *Session) SetName(name string) error {
	return s.append(Entry{Type: TypeName, Name: name})
}

// Get returns the entry with the given ID.
func (s *Session) Get(id string) (Entry, bool) {
	i, found := s.index[id]
	if !found {
		return Entry{}, false
	}
	return s.Entries[i], true
}

// Branch returns the entries from the root to the current leaf.
func (s *Session) Branch() []Entry {
	var out []Entry
	seen := map[string]bool{}
	for id := s.Leaf; id != "" && !seen[id]; {
		seen[id] = true
		e, found := s.Get(id)
		if !found {
			break
		}
		out = append(out, e)
		id = e.ParentID
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Context is the conversation state at the current leaf.
type Context struct {
	System    string
	ToolsHash string
	Messages  []llm.Message
}

// Context rebuilds what the model should see at the current leaf.
func (s *Session) Context() Context {
	var c Context
	for _, e := range s.Branch() {
		switch e.Type {
		case TypeSystem:
			c.System, c.ToolsHash = e.System, e.ToolsHash
			c.Messages = llm.StripThinking(c.Messages)
		case TypeCompaction:
			c.Messages = []llm.Message{agent.SummaryMessage(e.Summary)}
		case TypeMessage:
			if e.Message != nil {
				c.Messages = append(c.Messages, *e.Message)
			}
		}
	}
	c.Messages = repair(c.Messages)
	return c
}

// repair adds a result for every tool call left without one, which happens
// when the process dies while a tool is running.
func repair(msgs []llm.Message) []llm.Message {
	var out []llm.Message
	for i, m := range msgs {
		out = append(out, m)
		calls := m.ToolCalls()
		if m.Role != llm.Assistant || len(calls) == 0 {
			continue
		}
		if i+1 < len(msgs) && len(msgs[i+1].Content) > 0 && msgs[i+1].Content[0].Type == llm.BlockToolResult {
			continue
		}
		r := llm.Message{Role: llm.User}
		for _, c := range calls {
			r.Content = append(r.Content, llm.Block{Type: llm.BlockToolResult, ToolUseID: c.ID, IsError: true,
				Content: []llm.Block{llm.Text("[Interrupted: no result was recorded. It may have run partially.]")}})
		}
		out = append(out, r)
	}
	return out
}

// Usage sums the usage recorded in the whole file, all branches included.
func (s *Session) Usage() (u llm.Usage) {
	for _, e := range s.Entries {
		if e.Message != nil && e.Message.Usage != nil {
			u.Add(*e.Message.Usage)
		}
	}
	return u
}

// Info summarizes a stored session for listing.
type Info struct {
	Path     string
	Title    string
	Modified time.Time
}

// List returns the stored sessions for cwd, most recently used first.
func List(dir, cwd string) ([]Info, error) {
	d := filepath.Join(dir, dirFor(cwd))
	files, err := os.ReadDir(d)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, f := range files {
		st, err := f.Info()
		if err != nil || filepath.Ext(f.Name()) != ".jsonl" {
			continue
		}
		p := filepath.Join(d, f.Name())
		title, recorded := peek(p)
		if recorded != cwd {
			continue // another directory whose name maps to the same folder
		}
		out = append(out, Info{Path: p, Title: title, Modified: st.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Modified.After(out[j].Modified) })
	return out, nil
}

// peek reads the working directory and the name or first user message.
func peek(path string) (title, cwd string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	r := bufio.NewReader(f)
	first := ""
	for {
		line, err := r.ReadBytes('\n')
		// Cheap filter: only decode lines that can matter.
		if cwd == "" || bytes.HasPrefix(line, []byte(`{"type":"name"`)) || (first == "" && bytes.HasPrefix(line, []byte(`{"type":"message"`))) {
			var e Entry
			if json.Unmarshal(line, &e) == nil {
				switch {
				case e.Type == TypeHeader:
					cwd = e.Cwd
				case e.Type == TypeName:
					title = e.Name
				case e.Message != nil && e.Message.Role == llm.User:
					first = e.Message.PlainText()
				}
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", ""
			}
			break
		}
	}
	if title == "" {
		title = first
	}
	return title, cwd
}
