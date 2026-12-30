package transcript

import (
	"encoding/json"
	"strings"
)

// Ways a run used a skill.
const (
	// SkillInvoked is a call of the harness's skill tool.
	SkillInvoked = "invoked"
	// SkillRead is a tool result that holds a skill's SKILL.md, frontmatter
	// and all. review-core is never invoked: the review skills tell the
	// worker to read it, so a read is the only trace it leaves.
	SkillRead = "read"
)

// SkillUse is one use of a skill in a transcript. Plugin is the plugin the
// harness names, "" for none. OK is whether the call worked, nil when the
// transcript has no result for it. At is when it was called, unix seconds.
// The worker can write its transcript, so a use is its own report.
type SkillUse struct {
	Skill  string
	Plugin string
	How    string
	OK     *bool
	At     int64
}

// readSkill is the one skill a read counts for.
const readSkill = "review-core"

// skillAcc gathers a window's skill uses as ReadUsage reads the file. A call
// is in the window by its start, and its result can come later.
type skillAcc struct {
	u     *Usage
	calls map[string]int   // skill call id -> its index in u.Skills
	tools map[string]int64 // other tool call id in the window -> when
	// Copilot writes a call as a tool.execution_start and a skill.invoked,
	// in either order. started and invoked mark which of the two a row has,
	// so the other one joins it rather than adding a row.
	started, invoked []bool
}

func newSkillAcc(u *Usage) skillAcc {
	return skillAcc{u: u, calls: map[string]int{}, tools: map[string]int64{}}
}

// splitSkill splits plugin:skill.
func splitSkill(name string) (skill, plugin string) {
	if p, s, ok := strings.Cut(name, ":"); ok {
		return s, p
	}
	return name, ""
}

func (a *skillAcc) add(s SkillUse) int {
	a.u.Skills = append(a.u.Skills, s)
	a.started = append(a.started, false)
	a.invoked = append(a.invoked, false)
	return len(a.u.Skills) - 1
}

// call is a start of the skill tool with id. A Claude Code tool_use can be
// written on more than one line, so an id counts once.
func (a *skillAcc) call(id, name string, at int64) {
	if _, ok := a.calls[id]; ok && id != "" {
		return
	}
	skill, plugin := splitSkill(name)
	i := a.pair(skill, a.invoked, a.started)
	if i < 0 {
		i = a.add(SkillUse{Skill: skill, Plugin: plugin, How: SkillInvoked, At: at})
	}
	a.started[i] = true
	if id != "" {
		a.calls[id] = i
	}
}

// skillInvoked is Copilot's skill.invoked event.
func (a *skillAcc) skillInvoked(name, plugin string, at int64) {
	skill, _ := splitSkill(name)
	i := a.pair(skill, a.started, a.invoked)
	if i < 0 {
		i = a.add(SkillUse{Skill: skill, How: SkillInvoked, At: at})
	}
	a.invoked[i] = true
	if plugin != "" {
		a.u.Skills[i].Plugin = plugin
	}
}

// pair is the last row for skill that has has and lacks lacks, or -1.
func (a *skillAcc) pair(skill string, has, lacks []bool) int {
	for i := len(a.u.Skills) - 1; i >= 0; i-- {
		if a.u.Skills[i].Skill == skill && a.u.Skills[i].How == SkillInvoked && has[i] && !lacks[i] {
			return i
		}
	}
	return -1
}

// tool is a start of any other tool, whose result may be a read.
func (a *skillAcc) tool(id string, at int64) {
	if id != "" {
		a.tools[id] = at
	}
}

// result is the result of tool call id.
func (a *skillAcc) result(id string, ok bool, text string) {
	if i, found := a.calls[id]; found {
		a.u.Skills[i].OK = &ok
		return
	}
	at, found := a.tools[id]
	if !found {
		return
	}
	delete(a.tools, id)
	if ok && readsReviewCore(text) {
		a.add(SkillUse{Skill: readSkill, How: SkillRead, OK: &ok, At: at})
	}
}

// readsReviewCore reports whether a tool's output holds review-core's
// SKILL.md: a line that is its frontmatter's name, after the line number a
// read tool puts first. A search or a diff that names the file puts a path
// or a sign before the name, so it doesn't count.
func readsReviewCore(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimLeft(line, " ")
		if n := strings.IndexFunc(line, func(r rune) bool { return r < '0' || r > '9' }); n > 0 {
			rest := line[n:]
			if r, ok := strings.CutPrefix(rest, "\t"); ok {
				line = r
			} else if r, ok := strings.CutPrefix(rest, "→"); ok {
				line = r
			}
		}
		if strings.TrimRight(line, " \r") == "name: "+readSkill {
			return true
		}
	}
	return false
}

// claudeBlock is a content block of a Claude Code message.
type claudeBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

// claudeSkills reads the tool calls and results in a Claude Code message's
// content. A content it can't read is skipped: the line still counts for
// usage.
func (a *skillAcc) claudeSkills(content json.RawMessage, w *window) {
	if len(content) == 0 || content[0] != '[' {
		return
	}
	var blocks []claudeBlock
	if json.Unmarshal(content, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_use":
			if !w.in() {
				continue
			}
			if b.Name != "Skill" {
				a.tool(b.ID, w.at)
				continue
			}
			var in struct {
				Skill string `json:"skill"`
			}
			if json.Unmarshal(b.Input, &in) == nil && in.Skill != "" {
				a.call(b.ID, in.Skill, w.at)
			}
		case "tool_result":
			a.result(b.ToolUseID, !b.IsError, resultText(b.Content))
		}
	}
}

// resultText is a tool result's text: a string, or the text blocks of a
// list.
func resultText(c json.RawMessage) string {
	var s string
	if json.Unmarshal(c, &s) == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(c, &blocks) != nil {
		return ""
	}
	var b strings.Builder
	for _, x := range blocks {
		b.WriteString(x.Text)
		b.WriteByte('\n')
	}
	return b.String()
}

type copilotToolLine struct {
	Data struct {
		ToolCallID string          `json:"toolCallId"`
		ToolName   string          `json:"toolName"`
		Arguments  json.RawMessage `json:"arguments"`
		Success    bool            `json:"success"`
		Result     struct {
			Content json.RawMessage `json:"content"`
		} `json:"result"`
		Name       string `json:"name"`
		PluginName string `json:"pluginName"`
	} `json:"data"`
}

// copilotSkills reads a Copilot tool or skill event. Only those types are
// read a second time.
func (a *skillAcc) copilotSkills(typ string, b []byte, w *window) {
	switch typ {
	case "tool.execution_start", "tool.execution_complete", "skill.invoked":
	default:
		return
	}
	var l copilotToolLine
	if json.Unmarshal(b, &l) != nil {
		return
	}
	d := &l.Data
	if typ == "tool.execution_complete" {
		a.result(d.ToolCallID, d.Success, resultText(d.Result.Content))
		return
	}
	if !w.in() {
		return
	}
	switch {
	case typ == "skill.invoked":
		if d.Name != "" {
			a.skillInvoked(d.Name, d.PluginName, w.at)
		}
	case d.ToolName == "skill":
		var in struct {
			Skill string `json:"skill"`
		}
		if json.Unmarshal(d.Arguments, &in) == nil && in.Skill != "" {
			a.call(d.ToolCallID, in.Skill, w.at)
		}
	default:
		a.tool(d.ToolCallID, w.at)
	}
}
