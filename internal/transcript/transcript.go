// Package transcript reads a captain session's transcript and keeps only what
// the user typed and the assistant answered in prose. It reads Claude Code's
// session jsonl and Copilot CLI's events.jsonl.
//
// Tool calls, tool output, thinking, subagent turns and text the harness
// injects never come through: diffs, logs and env dumps are where secrets
// show up, and the text is meant for a model's brief.
//
// Both files are append-only, and compaction keeps the earlier messages in
// them, so a read after a compaction still sees what came before it.
package transcript

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Format names a transcript's file format.
type Format string

const (
	// Claude is a Claude Code session jsonl, one record per line.
	Claude Format = "claude"
	// Copilot is a Copilot CLI session-state events.jsonl, one event per line.
	Copilot Format = "copilot"
)

// Roles of a Message.
const (
	User      = "user"
	Assistant = "assistant"
)

// Message is one turn's prose.
type Message struct {
	Role string
	Text string
}

// Result is the prose a Read found after its mark.
type Result struct {
	// Messages are oldest first. When Cut is set, they are the newest ones
	// that fit the size cap, and the oldest of them may have lost its head.
	Messages []Message
	// Mark is the byte offset just past the last whole line read. Pass it to
	// the next Read to get only what comes after.
	Mark int64
	// Cut says the text went over the size cap. Dropped counts the messages
	// left out whole.
	Cut     bool
	Dropped int
}

// Text renders the messages as plain text, one block per message, with a
// line saying what the size cap cut. It is not quoted: the caller marks it
// as data before it goes into a brief. It fits in the max that Read was
// given, the cut notice included, unless max is too small for the notice
// alone, and then it is just the notice.
func (r *Result) Text() string {
	var b strings.Builder
	if r.Cut {
		b.WriteString(cutNotice(r.Dropped))
	}
	for i, m := range r.Messages {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(block(m))
	}
	return b.String()
}

func block(m Message) string { return m.Role + ":\n" + m.Text }

func cutNotice(dropped int) string {
	return fmt.Sprintf("[earlier text cut to fit the size cap: %d older messages left out]\n\n", dropped)
}

// Read returns the user and assistant prose in the transcript at path that
// comes after the byte offset since (0 for the whole file), with at most
// max bytes of rendered text (0 for no cap). Over the cap it keeps the
// newest text. A last line with no newline yet may still be being written,
// so Read leaves it for the next call.
func Read(path string, f Format, since int64, max int) (*Result, error) {
	parse, ok := parsers[f]
	if !ok {
		return nil, fmt.Errorf("transcript: unknown format %q", f)
	}
	if since < 0 {
		return nil, fmt.Errorf("transcript: negative mark %d", since)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	defer file.Close()
	if err := atLineStart(file, since); err != nil {
		return nil, err
	}
	r := &Result{Mark: since}
	in := bufio.NewReaderSize(file, 64<<10)
	for {
		line, err := in.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("transcript: read %s: %w", path, err)
		}
		r.Mark += int64(len(line))
		// A line that isn't JSON, or isn't a shape this reader knows, holds
		// no prose it can vouch for, so it is skipped rather than failing
		// the whole read.
		r.Messages = append(r.Messages, parse(line)...)
	}
	r.fit(max)
	return r, nil
}

// atLineStart seeks to since and checks it is where a line starts, so a
// stale or wrong mark fails instead of reading from mid-record.
func atLineStart(file *os.File, since int64) error {
	if since == 0 {
		return nil
	}
	if _, err := file.Seek(since-1, io.SeekStart); err != nil {
		return fmt.Errorf("transcript: %w", err)
	}
	var b [1]byte
	if _, err := io.ReadFull(file, b[:]); err != nil {
		return fmt.Errorf("transcript: mark %d is past the end of the file", since)
	}
	if b[0] != '\n' {
		return fmt.Errorf("transcript: mark %d is not at the start of a line", since)
	}
	return nil
}

// fit keeps the newest messages that fit in max bytes of Text, cutting the
// head off the oldest one kept when only part of it fits.
func (r *Result) fit(max int) {
	if max <= 0 || len(r.Text()) <= max {
		return
	}
	r.Cut = true
	// Leave room for the cut notice at its longest, with every message
	// dropped, so Text fits whatever the count turns out to be.
	room := max - len(cutNotice(len(r.Messages)))
	start, size := len(r.Messages), 0
	sep := func() int { // the blank line before a block already kept
		if start < len(r.Messages) {
			return 2
		}
		return 0
	}
	for start > 0 {
		n := len(block(r.Messages[start-1])) + sep()
		if size+n > room {
			break
		}
		size += n
		start--
	}
	keep := r.Messages[start:]
	if start > 0 {
		m := r.Messages[start-1]
		left := room - size - sep() - (len(block(m)) - len(m.Text))
		if left > 0 {
			if m.Text = tail(m.Text, left); m.Text != "" {
				keep = append([]Message{m}, keep...)
			}
		}
	}
	r.Dropped = len(r.Messages) - len(keep)
	r.Messages = keep
}

// tail is the last n or fewer bytes of s, starting on a rune boundary.
func tail(s string, n int) string {
	s = s[len(s)-n:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}

var parsers = map[Format]func([]byte) []Message{
	Claude:  claudeLine,
	Copilot: copilotLine,
}

// claudeRecord is the part of a Claude Code jsonl line the reader looks at.
type claudeRecord struct {
	Type             string `json:"type"`
	IsMeta           bool   `json:"isMeta"`
	IsSidechain      bool   `json:"isSidechain"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	Origin           *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// claudeLine takes the text blocks of a user or assistant line. It skips
// tool_use, tool_result and thinking blocks, subagent (sidechain) lines,
// meta lines such as loaded skills, the compaction summary (which retells
// earlier text), prompts the harness sent rather than a person, and Claude
// Code's own <synthetic> assistant lines.
func claudeLine(line []byte) []Message {
	var rec claudeRecord
	if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
		return nil
	}
	switch rec.Type {
	case User:
		if rec.IsMeta || rec.IsCompactSummary || (rec.Origin != nil && rec.Origin.Kind != "" && rec.Origin.Kind != "human") {
			return nil
		}
	case Assistant:
		if rec.Message.Model == "<synthetic>" {
			return nil
		}
	default:
		return nil
	}
	var texts []string
	var s string
	if json.Unmarshal(rec.Message.Content, &s) == nil {
		texts = []string{s}
	} else {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			return nil
		}
		for _, b := range blocks {
			if b.Type == "text" {
				texts = append(texts, b.Text)
			}
		}
	}
	var out []Message
	for _, t := range texts {
		t = strings.TrimSpace(t)
		if rec.Type == User {
			if c, ok := slashCommand(t); ok {
				t = c
			} else if injected(t) {
				continue
			}
		}
		if t == "" {
			continue
		}
		out = append(out, Message{Role: rec.Type, Text: t})
	}
	return out
}

// slashCommand turns Claude Code's record of a typed slash command, its
// <command-name>, <command-message> and <command-args> tags, back into what
// the user typed: the command and its args.
func slashCommand(t string) (string, bool) {
	if !strings.HasPrefix(t, "<command-name>") && !strings.HasPrefix(t, "<command-message>") {
		return "", false
	}
	name := between(t, "<command-name>", "</command-name>")
	args := between(t, "<command-args>", "</command-args>")
	return strings.TrimSpace(name + " " + args), true
}

// between is the trimmed text from open to the next close in s, or "".
func between(s, open, close string) string {
	_, rest, ok := strings.Cut(s, open)
	if !ok {
		return ""
	}
	in, _, _ := strings.Cut(rest, close)
	return strings.TrimSpace(in)
}

// injectedPrefixes start user-role text that Claude Code wrote, not the
// user: shell commands run with "!" and their output, slash command output,
// background task notices, hook and system reminders.
var injectedPrefixes = []string{
	"<bash-input>", "<bash-stdout>", "<bash-stderr>",
	"<local-command-stdout>", "<local-command-stderr>", "<local-command-caveat>",
	"<task-notification>", "<system-reminder>", "<user-prompt-submit-hook>",
	"[Request interrupted by user",
}

func injected(t string) bool {
	for _, p := range injectedPrefixes {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

// copilotEvent is the part of a Copilot CLI events.jsonl line the reader
// looks at.
type copilotEvent struct {
	Type    string `json:"type"`
	AgentID string `json:"agentId"`
	Data    struct {
		Content string `json:"content"`
		Source  string `json:"source"`
	} `json:"data"`
}

// copilotLine takes the content of a user.message or assistant.message
// event. It skips subagent events (they carry an agentId), user messages
// with a source (memory injections, a subagent's prompt, a scheduled
// prompt), and every tool, hook and session event. It reads content, not
// transformedContent, which adds the harness's own context.
func copilotLine(line []byte) []Message {
	var ev copilotEvent
	if json.Unmarshal(line, &ev) != nil || ev.AgentID != "" {
		return nil
	}
	var role string
	switch ev.Type {
	case "user.message":
		if ev.Data.Source != "" {
			return nil
		}
		role = User
	case "assistant.message":
		role = Assistant
	default:
		return nil
	}
	t := strings.TrimSpace(ev.Data.Content)
	if t == "" {
		return nil
	}
	return []Message{{Role: role, Text: t}}
}
