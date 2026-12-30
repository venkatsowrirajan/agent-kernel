package transcript

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// Usage statuses.
const (
	// UsageOK is a whole read of a file that parsed.
	UsageOK = "ok"
	// UsagePartial is a read that skipped something: a line that wasn't
	// JSON, a last line cut short, or the part of the file past MaxUsageBytes.
	// The numbers count only what was read.
	UsagePartial = "partial"
	// UsageMissing is a transcript that couldn't be opened.
	UsageMissing = "missing"
)

// MaxUsageBytes is how much of a transcript ReadUsage reads. The rest of a
// bigger file is left out and the read is partial.
const MaxUsageBytes = 64 << 20

// maxLine is the longest line ReadUsage parses. A longer one ends the read
// as partial, so a file with no newlines can't fill memory.
const maxLine = 8 << 20

// Usage is what a run used, as its harness wrote it in the transcript. Every
// number is the harness's own report and an estimate: the kernel checks
// none of them, and the worker can write the file.
type Usage struct {
	Status string
	// Detail says what a partial or missing read left out.
	Detail string
	// Model and Effort are the last ones the harness reported in the window,
	// "" for none.
	Model  string
	Effort string
	// ModelChanges are the times the model changed in the window: a Copilot
	// session.model_change to a new model, or a Claude Code reply from a
	// different model than the reply before it in the window.
	ModelChanges []ModelChange
	// Tokens. Input leaves out cached tokens, as Claude's API counts it.
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// CostUSD is Claude Code's own cost estimate (cost-state totalCostUSD).
	CostUSD float64
	// NanoAIU and PremiumRequests are Copilot's own accounting.
	NanoAIU         int64
	PremiumRequests float64
	// Compactions counts context compactions in the window.
	Compactions int
	// Skills are the skills the window's calls used, in the order called.
	Skills []SkillUse
}

// ModelChange is one change of model. Source is what Copilot says caused
// it, such as managed_settings, or "observed" for Claude Code.
type ModelChange struct {
	From   string
	To     string
	Source string
}

func (c ModelChange) String() string { return fmt.Sprintf("%s -> %s (%s)", c.From, c.To, c.Source) }

// ReadUsage reads the usage in the transcript at path from lines stamped
// after from and up to to, both unix seconds. A session resumed across
// several runs is one file, so each run reads its own window: from is when
// the run before it on the file ended (0 for none) and to is when it ended.
// A message is counted in the window of its first line only, so the windows
// of a file's runs add up to the whole file.
//
// Claude Code's cost and Copilot's AIU are running totals for the session,
// so the window's share is its last total less the last one before it.
//
// ReadUsage never fails: a file it can't open is UsageMissing, and one it
// can't read whole is UsagePartial with what it read.
func ReadUsage(ctx context.Context, path string, f Format, from, to int64) *Usage {
	u := &Usage{Status: UsageOK}
	var acc usageAcc
	switch f {
	case Claude:
		acc = &claudeUsage{u: u, seen: map[string]bool{}, skills: newSkillAcc(u)}
	case Copilot:
		acc = &copilotUsage{u: u, seen: map[string]bool{}, skills: newSkillAcc(u)}
	default:
		u.Status, u.Detail = UsageMissing, fmt.Sprintf("unknown format %q", f)
		return u
	}
	file, err := os.Open(path)
	if err != nil {
		u.Status, u.Detail = UsageMissing, err.Error()
		return u
	}
	defer file.Close()
	var notes []string
	partial := func(why string) {
		u.Status = UsagePartial
		notes = append(notes, why)
	}
	if st, err := file.Stat(); err == nil && st.Size() > MaxUsageBytes {
		partial(fmt.Sprintf("read the first %d of %d bytes", MaxUsageBytes, st.Size()))
	}
	sc := bufio.NewScanner(io.LimitReader(file, MaxUsageBytes))
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	sc.Split(wholeLines)
	w := window{from: from, to: to}
	bad := 0
	for n := 0; sc.Scan(); n++ {
		if n%1000 == 0 && ctx.Err() != nil {
			partial("stopped: " + ctx.Err().Error())
			break
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !acc.line(line, &w) {
			bad++
		}
	}
	switch err := sc.Err(); {
	case errors.Is(err, errCutLine):
		partial("the last line has no newline")
	case errors.Is(err, bufio.ErrTooLong):
		partial(fmt.Sprintf("stopped at a line over %d bytes", maxLine))
	case err != nil:
		partial(err.Error())
	}
	if bad > 0 {
		partial(fmt.Sprintf("%d lines weren't JSON", bad))
	}
	acc.finish()
	for i, n := range notes {
		if i > 0 {
			u.Detail += "; "
		}
		u.Detail += n
	}
	return u
}

var errCutLine = errors.New("last line has no newline")

// wholeLines is bufio.ScanLines, but a last line with no newline is an
// error: the harness was cut off while it wrote it.
func wholeLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, errCutLine
	}
	return 0, nil, nil
}

// window tracks the time of the line being read. A line with no timestamp,
// like Claude Code's cost-state, takes the last one seen.
type window struct {
	from, to int64
	at       int64
}

func (w *window) stamp(ts string) {
	if ts == "" {
		return
	}
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		w.at = t.Unix()
	}
}

func (w *window) before() bool { return w.at <= w.from }
func (w *window) in() bool     { return w.at > w.from && w.at <= w.to }

// total is a running total the harness writes: the window's share is its
// last value in the window less its last value before. A total that went
// down was reset, so the window's last value is all of it.
type total struct {
	base, last float64
	seen       bool
}

func (t *total) add(v float64, w *window) {
	switch {
	case w.before():
		t.base = v
	case w.in():
		t.last, t.seen = v, true
	}
}

func (t *total) value() float64 {
	if !t.seen {
		return 0
	}
	if t.last < t.base {
		return t.last
	}
	return t.last - t.base
}

type usageAcc interface {
	// line reads one line, and reports false if it wasn't JSON.
	line(b []byte, w *window) bool
	finish()
}

// observe records model m as the latest, and a change from the one before.
func (u *Usage) observe(m, source string) {
	if m == "" {
		return
	}
	if u.Model != "" && u.Model != m {
		u.ModelChanges = append(u.ModelChanges, ModelChange{From: u.Model, To: m, Source: source})
	}
	u.Model = m
}

type claudeUsage struct {
	u      *Usage
	seen   map[string]bool // message ids already counted
	cost   total
	skills skillAcc
}

type claudeUsageLine struct {
	Type         string   `json:"type"`
	Subtype      string   `json:"subtype"`
	Timestamp    string   `json:"timestamp"`
	IsSidechain  bool     `json:"isSidechain"`
	Effort       string   `json:"effort"`
	TotalCostUSD *float64 `json:"totalCostUSD"`
	Message      struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			Input      int64 `json:"input_tokens"`
			Output     int64 `json:"output_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// line reads a Claude Code session line. Claude Code writes one line per
// content block of a reply, each with the reply's whole usage, so a reply
// counts once by its message id. A subagent's (sidechain) tokens count, but
// its model isn't the session's.
func (c *claudeUsage) line(b []byte, w *window) bool {
	var l claudeUsageLine
	if json.Unmarshal(b, &l) != nil {
		return false
	}
	w.stamp(l.Timestamp)
	if l.Type == Assistant || l.Type == User {
		c.skills.claudeSkills(l.Message.Content, w)
	}
	switch {
	case l.Type == "cost-state" && l.TotalCostUSD != nil:
		c.cost.add(*l.TotalCostUSD, w)
	case l.Type == "system" && l.Subtype == "compact_boundary":
		if w.in() {
			c.u.Compactions++
		}
	case l.Type == Assistant && l.Message.Model != "<synthetic>":
		id := l.Message.ID
		if id != "" {
			if c.seen[id] {
				return true
			}
			c.seen[id] = true
		}
		if !w.in() {
			return true
		}
		if us := l.Message.Usage; us != nil {
			c.u.InputTokens += us.Input
			c.u.OutputTokens += us.Output
			c.u.CacheReadTokens += us.CacheRead
			c.u.CacheWriteTokens += us.CacheWrite
		}
		if !l.IsSidechain {
			c.u.observe(l.Message.Model, "observed")
			if l.Effort != "" {
				c.u.Effort = l.Effort
			}
		}
	}
	return true
}

func (c *claudeUsage) finish() { c.u.CostUSD = c.cost.value() }

type copilotUsage struct {
	u            *Usage
	seen         map[string]bool // usage ids already counted
	nano, premia total
	skills       skillAcc
}

type copilotUsageLine struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	AgentID   string `json:"agentId"`
	Data      struct {
		SelectedModel   string `json:"selectedModel"`
		ReasoningEffort string `json:"reasoningEffort"`
		Source          string `json:"source"`
		NewModel        string `json:"newModel"`
		PreviousModel   string `json:"previousModel"`
		Usage           *struct {
			Accounting struct {
				UsageID string `json:"usageId"`
			} `json:"accounting"`
			Model           string `json:"model"`
			ReasoningEffort string `json:"reasoningEffort"`
			Input           int64  `json:"inputTokens"`
			Output          int64  `json:"outputTokens"`
			CacheRead       int64  `json:"cacheReadTokens"`
			CacheWrite      int64  `json:"cacheWriteTokens"`
		} `json:"usage"`
		TotalNanoAiu         *float64 `json:"totalNanoAiu"`
		TotalPremiumRequests *float64 `json:"totalPremiumRequests"`
		AccountingSnapshot   *struct {
			TotalNanoAiu            float64 `json:"totalNanoAiu"`
			TotalPremiumRequestCost float64 `json:"totalPremiumRequestCost"`
		} `json:"accountingSnapshot"`
	} `json:"data"`
}

// line reads a Copilot CLI events.jsonl event. Tokens come from
// session.usage_record, one per model call. Copilot's inputTokens include
// the cached ones, so Input is what's left. AIU and premium requests are
// session totals from session.usage_checkpoint and session.shutdown.
func (c *copilotUsage) line(b []byte, w *window) bool {
	var l copilotUsageLine
	if json.Unmarshal(b, &l) != nil {
		return false
	}
	w.stamp(l.Timestamp)
	c.skills.copilotSkills(l.Type, b, w)
	d := &l.Data
	switch l.Type {
	case "session.usage_checkpoint":
		if d.TotalNanoAiu != nil {
			c.nano.add(*d.TotalNanoAiu, w)
		}
		if d.TotalPremiumRequests != nil {
			c.premia.add(*d.TotalPremiumRequests, w)
		}
	case "session.shutdown":
		if s := d.AccountingSnapshot; s != nil {
			c.nano.add(s.TotalNanoAiu, w)
			c.premia.add(s.TotalPremiumRequestCost, w)
		}
	}
	if !w.in() {
		return true
	}
	switch l.Type {
	case "session.start", "session.resume":
		if l.AgentID == "" {
			c.setModel(d.SelectedModel)
			c.setEffort(d.ReasoningEffort)
		}
	case "session.model_change":
		if l.AgentID == "" && d.NewModel != "" && d.NewModel != d.PreviousModel {
			c.u.ModelChanges = append(c.u.ModelChanges, ModelChange{From: d.PreviousModel, To: d.NewModel, Source: d.Source})
			c.u.Model = d.NewModel
		}
		c.setEffort(d.ReasoningEffort)
	case "session.compaction_complete":
		c.u.Compactions++
	case "session.usage_record":
		us := d.Usage
		if us == nil || c.seen[us.Accounting.UsageID] {
			return true
		}
		if us.Accounting.UsageID != "" {
			c.seen[us.Accounting.UsageID] = true
		}
		c.u.InputTokens += max(us.Input-us.CacheRead-us.CacheWrite, 0)
		c.u.OutputTokens += us.Output
		c.u.CacheReadTokens += us.CacheRead
		c.u.CacheWriteTokens += us.CacheWrite
		if l.AgentID == "" {
			c.setModel(us.Model)
			c.setEffort(us.ReasoningEffort)
		}
	}
	return true
}

// setModel records the model Copilot runs on. Only a session.model_change
// counts as a change: a call can name a model of its own, such as a
// subagent's.
func (c *copilotUsage) setModel(m string) {
	if m != "" {
		c.u.Model = m
	}
}

func (c *copilotUsage) setEffort(e string) {
	if e != "" {
		c.u.Effort = e
	}
}

func (c *copilotUsage) finish() {
	c.u.NanoAIU = int64(c.nano.value())
	c.u.PremiumRequests = c.premia.value()
}
