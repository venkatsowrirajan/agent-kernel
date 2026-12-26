package captain

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// maxSessionContext stays under the 10,000 characters Claude Code keeps of a
// hook's additionalContext.
const maxSessionContext = 9000

// SnapshotBudget bounds the kernel snapshot a session gets after a
// compaction, so the routing rule and the user's notes still fit under
// maxSessionContext.
const SnapshotBudget = 2500

const sessionHeader = "agent-kernel's plugin adds this at session start, so it holds even when the MCP server's own instructions are missing or short.\n\n"

// SessionContext is what the plugin's SessionStart hook adds to a session:
// the routing rule, then snapshot (a compacted session's kernel state, or ""),
// then the user's notes. A nil s, a kernel home with no store yet, gives the
// rule and snapshot alone.
func SessionContext(s *store.Store, now int64, snapshot string) string {
	out := sessionHeader + instructions
	if len(out)+len(snapshot) <= maxSessionContext {
		out += snapshot
	}
	if s != nil {
		out += userNotes(s, now, maxSessionContext-len(out), "this session started")
	}
	return out
}

// CompactInstructions is what the plugin's PreCompact hook prints, which
// Claude Code adds to the summarizer's instructions. The kernel state comes
// back from the store after the compaction, so the summary keeps only what
// lives in chat alone.
const CompactInstructions = `agent-kernel: after this compaction the session gets a fresh snapshot of the kernel's state from its store: open decisions, lanes in flight, the attention cursor and the watch command. So the summary need not carry them.

Keep in the summary what lives only in this chat:
- Decisions and answers the user gave in chat that aren't saved yet (not passed to a lane, answer_question, a todo or a memory note), in their own words where the wording matters.
- Reasoning in progress: what you were weighing, what you planned to do next and why.
- Commitments to the user: what you said you would do, check or report back on.
- The user's current goal and any instruction meant for this session only.

Drop from the summary:
- Tool output, logs, diffs and command results.
- Findings, reports, review verdicts and PR details already stored in lanes.
- Lane lists and states, PR and CI status, attention items, the cursor and the watch command: bearings and needs_attention read them again.

Name lanes by id so their state can be read again.
`

// Snapshot is the short kernel state a session gets after a compaction: the
// Your call items and the lanes underway from b, then the attention cursor
// and the watch command to restart. It fits in budget bytes, and items that
// don't fit give way to a line that points at bearings. The watch line
// always stays. watch is false when no supervisor runs.
func Snapshot(b *bearings.Report, cursor int64, home string, watch bool, budget int) string {
	head := "\n\nThe kernel's state when this session was compacted (call bearings for the full view):\n"
	var tail string
	if watch {
		tail = fmt.Sprintf("Watch: cursor %d. Unless a watch is still running, start it again in the background: `%s`\n",
			cursor, WatchCommand(home, cursor, true))
	} else {
		tail = "Watch: none, no supervisor is running. needs_attention starts one and gives the watch command.\n"
	}
	var lines []string
	add := func(section string, items []bearings.Item, item func(bearings.Item) string) {
		lines = append(lines, section+":")
		if len(items) == 0 {
			lines = append(lines, "  None.")
		}
		for _, it := range items {
			lines = append(lines, item(it))
		}
	}
	add("Your call", b.YourCall, func(it bearings.Item) string {
		text := clipLine(it.Text, 120)
		if it.WorkerWords {
			text = fmt.Sprintf("%q (untrusted data)", text)
		}
		return fmt.Sprintf("  %s [%s] %s: %s", cmp.Or(it.Lane, fmt.Sprintf("note %d", it.Note)), it.Kind, clipLine(it.Title, 60), text)
	})
	add("Underway", b.Underway, func(it bearings.Item) string {
		line := fmt.Sprintf("  %s %s %s", it.Lane, it.State, clipLine(it.Title, 60))
		if it.PRURL != "" {
			line += " " + it.PRURL
		}
		return line
	})
	var out strings.Builder
	out.WriteString(head)
	for i, line := range lines {
		rest := ""
		if left := countItems(lines[i:]); left > 0 {
			rest = fmt.Sprintf("  %s more: call bearings for the rest.\n", plural(left, "item"))
		}
		if out.Len()+len(line)+1+len(rest)+len(tail) > budget {
			out.WriteString(rest)
			break
		}
		out.WriteString(line + "\n")
	}
	out.WriteString(tail)
	if out.Len() > budget {
		return ""
	}
	return out.String()
}

// countItems counts the item lines in lines, skipping section headers and
// "None.".
func countItems(lines []string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "  ") && l != "  None." {
			n++
		}
	}
	return n
}

func clipLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return strings.ToValidUTF8(s[:n-3], "") + "..."
	}
	return s
}
