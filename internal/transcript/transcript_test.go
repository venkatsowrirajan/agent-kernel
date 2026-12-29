package transcript

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The fixtures are synthetic. They copy the shape of lines that Claude Code
// 2.1.358 and Copilot CLI 1.0.130-9 wrote, and plant marker words in every
// part the reader must drop.
var fixtures = []struct {
	name   string
	format Format
	want   []Message
}{
	{"claude.jsonl", Claude, []Message{
		{User, "Keep PR descriptions short, please."},
		{Assistant, "I'll check the open PRs first."},
		{User, "Ship it on Friday."},
		{User, "/review-pr 515 check the tests"},
		{User, "/compact"},
		{Assistant, "Noted: short PR descriptions, ship Friday."},
		{User, "What's next after the compaction?"},
		{Assistant, "Next is the stow lane."},
	}},
	{"copilot-events.jsonl", Copilot, []Message{
		{User, "Use the cheap model for stow lanes."},
		{Assistant, "Noted, stow lanes use the cheap model."},
		{User, "Carry on after the compaction."},
		{Assistant, "Carrying on with the stow lane."},
	}},
}

// dropped are the marker words planted in tool calls, tool output, thinking,
// subagent turns, harness text and compaction summaries.
var dropped = []string{
	"SECRET", "FAKE", "META-SKILL", "SIDECHAIN", "SUBAGENT", "REMINDER",
	"SYNTHETIC", "SUMMARY", "MEMORY-INJECTION", "TRANSFORMED", "NOTIFICATION",
	"SCHEDULED", "bash-", "task-notification", "HOOK-PROMPT", "LOCAL-",
	"SUBMIT-HOOK", "interrupted", "command-",
}

func TestReadFixtures(t *testing.T) {
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			path := filepath.Join("testdata", fx.name)
			r, err := Read(path, fx.format, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.Messages, fx.want) {
				t.Errorf("messages:\n got %q\nwant %q", r.Messages, fx.want)
			}
			if size := fileSize(t, path); r.Mark != size {
				t.Errorf("mark %d, want the file size %d", r.Mark, size)
			}
			if r.Cut || r.Dropped != 0 {
				t.Errorf("cut %v dropped %d with no cap", r.Cut, r.Dropped)
			}
			text := r.Text()
			for _, w := range dropped {
				if strings.Contains(text, w) {
					t.Errorf("text has %q:\n%s", w, text)
				}
			}
		})
	}
}

// TestReadSinceMark grows a transcript line by line, as a live session
// does, and reads after each mark. Every read covers only new lines, and
// together they make up the whole file's text.
func TestReadSinceMark(t *testing.T) {
	for _, fx := range fixtures {
		t.Run(fx.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", fx.name))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "t.jsonl")
			var got []Message
			var mark int64
			for _, line := range bytes.SplitAfter(data, []byte("\n")) {
				appendFile(t, path, line)
				r, err := Read(path, fx.format, mark, 0)
				if err != nil {
					t.Fatal(err)
				}
				if r.Mark != fileSize(t, path) {
					t.Fatalf("mark %d, want %d", r.Mark, fileSize(t, path))
				}
				got = append(got, r.Messages...)
				mark = r.Mark
			}
			if !reflect.DeepEqual(got, fx.want) {
				t.Errorf("reads in a row:\n got %q\nwant %q", got, fx.want)
			}
		})
	}
}

// TestReadUnterminatedLine leaves a last line with no newline for the next
// read even when it is already whole JSON, since the writer may not be done.
func TestReadUnterminatedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	first := `{"type":"user.message","data":{"content":"one"}}` + "\n"
	last := `{"type":"assistant.message","data":{"content":"two"}}`
	appendFile(t, path, []byte(first+last))
	r, err := Read(path, Copilot, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Message{{User, "one"}}; !reflect.DeepEqual(r.Messages, want) || r.Mark != int64(len(first)) {
		t.Fatalf("got %q mark %d, want %q mark %d", r.Messages, r.Mark, want, len(first))
	}
}

// TestReadPartialLine leaves a line still being written for the next read.
func TestReadPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	first := `{"type":"user.message","data":{"content":"one"}}` + "\n"
	half := `{"type":"assistant.message","data":{"content":"tw`
	appendFile(t, path, []byte(first+half))
	r, err := Read(path, Copilot, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Message{{User, "one"}}; !reflect.DeepEqual(r.Messages, want) || r.Mark != int64(len(first)) {
		t.Fatalf("got %q mark %d, want %q mark %d", r.Messages, r.Mark, want, len(first))
	}
	appendFile(t, path, []byte(`o"}}`+"\n"))
	r, err = Read(path, Copilot, r.Mark, 0)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Message{{Assistant, "two"}}; !reflect.DeepEqual(r.Messages, want) {
		t.Fatalf("got %q, want %q", r.Messages, want)
	}
}

func TestReadCap(t *testing.T) {
	path := filepath.Join("testdata", "claude.jsonl")
	all, err := Read(path, Claude, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	full := all.Text()
	notice := len(cutNotice(len(all.Messages)))
	cases := []struct {
		name    string
		max     int
		want    []Message
		dropped int
	}{
		{"fits", len(full), all.Messages, 0},
		{"whole messages", notice + len("user:\nWhat's next after the compaction?\n\nassistant:\nNext is the stow lane."),
			all.Messages[6:], 6},
		{"head cut", notice + len("user:\ncompaction?\n\nassistant:\nNext is the stow lane."),
			[]Message{{User, "compaction?"}, {Assistant, "Next is the stow lane."}}, 6},
		{"newest cut", notice + len("assistant:\nstow lane."), []Message{{Assistant, "stow lane."}}, 7},
		{"no room for text", notice + len("assistant:\n"), []Message{}, 8},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Read(path, Claude, 0, c.max)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.Messages, c.want) || r.Dropped != c.dropped {
				t.Fatalf("got %q dropped %d, want %q dropped %d", r.Messages, r.Dropped, c.want, c.dropped)
			}
			if cut := c.dropped > 0 || c.name == "head cut"; r.Cut != cut {
				t.Fatalf("cut %v, want %v", r.Cut, cut)
			}
			text := r.Text()
			if r.Cut && !strings.HasPrefix(text, "[earlier text cut to fit the size cap") {
				t.Errorf("cut text doesn't say so:\n%s", text)
			}
			if len(text) > c.max {
				t.Errorf("text %d bytes, over the cap %d", len(text), c.max)
			}
		})
	}
}

// TestFitDropsEmptyTail drops a message whose kept tail would start inside
// a multibyte rune and so be empty.
func TestFitDropsEmptyTail(t *testing.T) {
	r := &Result{Messages: []Message{{User, strings.Repeat("a", 100) + "ñ"}}}
	r.fit(len(cutNotice(1)) + len("user:\n") + 1)
	if len(r.Messages) != 0 || r.Dropped != 1 || !r.Cut {
		t.Fatalf("got %q dropped %d cut %v, want nothing kept and 1 dropped", r.Messages, r.Dropped, r.Cut)
	}
}

func TestTailRuneBoundary(t *testing.T) {
	if got := tail("añb", 2); got != "b" {
		t.Errorf("tail cut inside a rune: %q", got)
	}
	if got := tail("añb", 3); got != "ñb" {
		t.Errorf("tail %q", got)
	}
}

func TestReadErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.jsonl")
	appendFile(t, path, []byte(`{"type":"user.message","data":{"content":"hi"}}`+"\n"))
	cases := []struct {
		name   string
		path   string
		format Format
		since  int64
		want   string
	}{
		{"missing", filepath.Join(dir, "none.jsonl"), Copilot, 0, "no such file"},
		{"directory", dir, Copilot, 0, "is a directory"},
		{"unknown format", path, "codex", 0, "unknown format"},
		{"negative mark", path, Copilot, -1, "negative mark"},
		{"mid-line mark", path, Copilot, 5, "not at the start of a line"},
		{"mark past end", path, Copilot, 1000, "past the end"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Read(c.path, c.format, c.since, 0)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, %v, want an error with %q", r, err, c.want)
			}
		})
	}
}

func TestReadUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no read permission")
	}
	path := filepath.Join(t.TempDir(), "t.jsonl")
	appendFile(t, path, []byte("{}\n"))
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path, Claude, 0, 0); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("got %v, want permission denied", err)
	}
}

func appendFile(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Size()
}
