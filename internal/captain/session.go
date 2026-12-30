package captain

import (
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/bearings"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// maxSessionContext stays under the 10,000 characters Claude Code keeps of a
// hook's additionalContext.
const maxSessionContext = 9000

// snapshotBudget is the most a compacted session's kernel snapshot gets,
// and snapshotFloor what it keeps however many notes the user has. The
// notes are fitted first, into what the rule and snapshotFloor leave, and
// the snapshot gets the rest, up to snapshotBudget.
const (
	snapshotBudget = 2500
	snapshotFloor  = 1000
)

const sessionHeader = "agent-kernel's plugin adds this at session start, so it holds even when the MCP server's own instructions are missing or short.\n\n"

// SessionContext is what the plugin's SessionStart hook adds to a session:
// the routing rule, then for a compacted session (snapshot not nil) the
// kernel snapshot, then the user's notes. The notes are fitted first, and
// snapshot is called with the room they leave. A nil s, a kernel home with
// no store yet, gives no notes.
func SessionContext(s *store.Store, now int64, snapshot func(budget int) string) string {
	out := sessionHeader + instructions
	room := maxSessionContext - len(out)
	notes := ""
	if s != nil {
		noteRoom := room
		if snapshot != nil {
			noteRoom -= snapshotFloor
		}
		notes = userNotes(s, now, noteRoom, "this session started")
	}
	if snapshot != nil {
		out += snapshot(min(snapshotBudget, room-len(notes)))
	}
	return out + notes
}

// CompactInstructions is what the plugin's PreCompact hook prints in a
// captain session, which Claude Code adds to the summarizer's instructions. The kernel state comes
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

// SnapshotUnavailable stands in for the snapshot when ak.db can't be read,
// since the PreCompact text told the summary to drop that state.
const SnapshotUnavailable = "\n\nThe kernel's state couldn't be read after this compaction: call bearings and needs_attention for it.\n"

// SnapshotWatch is the snapshot's watch line for a captain session: the
// cursor and the command that starts the watch again, or noWatch when no
// supervisor runs. The watch covers workspace, "" for every one, and
// records itself against captain session row session (0 for none), so the
// dashboard still sees the captain listening after a compaction.
func SnapshotWatch(home string, cursor int64, leader bool, workspace string, session int64) string {
	if !leader {
		return noWatch
	}
	return fmt.Sprintf("watch: cursor %d. Unless a watch is still running, start it again in the background: `%s`. Without a background shell, call wait_attention.\n",
		cursor, WatchCommand(home, cursor, true, workspace, session))
}

// Snapshot is the short kernel state a session gets after a compaction: the
// Your call items and the lanes underway from b, then watch, the watch line
// for a captain session or "" for any other. It fits in budget bytes. Items
// that don't fit give way to a line per section that points at bearings, and
// the watch line stays. When even the heading, that line and the watch line don't fit,
// it is "".
func Snapshot(b *bearings.Report, watch string, budget int) string {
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
		return fmt.Sprintf("  %s [%s] %s: %s", itemLabel(it), it.Kind, clipLine(it.Title, 60), text)
	})
	add("Underway", b.Underway, func(it bearings.Item) string {
		line := fmt.Sprintf("  %s %s %s", it.Lane, it.State, clipLine(it.Title, 60))
		if it.PRURL != "" {
			line += " " + it.PRURL
		}
		return line
	})
	var out strings.Builder
	out.WriteString("\n\nThe kernel's state when this session was compacted (call bearings for the full view):\n")
	rest := strings.Join(lines, "\n") + "\n"
	for i, line := range lines {
		if out.Len()+len(rest)+len(watch) <= budget {
			out.WriteString(rest) // the rest fits, with no more line
			break
		}
		// Writing this line must leave room for the more line after it.
		if out.Len()+len(line)+1+len(moreLine(lines[i+1:]))+len(watch) > budget {
			out.WriteString(moreLine(lines[i:]))
			break
		}
		out.WriteString(line + "\n")
		rest = rest[len(line)+1:]
	}
	out.WriteString(watch)
	if out.Len() > budget {
		return ""
	}
	return out.String()
}

// itemLabel names what a Your call item is about: its lane, else its note,
// else its repo's notes (a memory budget item has neither lane nor note).
func itemLabel(it bearings.Item) string {
	switch {
	case it.Lane != "":
		return it.Lane
	case it.Note != 0:
		return fmt.Sprintf("note %d", it.Note)
	case it.Repo != "":
		return it.Repo
	}
	return "user notes"
}

// moreLine points at bearings for the items in lines, which may start
// partway into a section, or is "" when lines is empty. Each section keeps
// its header and its own count, so a cut in Your call doesn't count the
// lanes underway as Your call items or drop the Underway section.
func moreLine(lines []string) string {
	var b strings.Builder
	n := 0
	flush := func() {
		if n > 0 {
			fmt.Fprintf(&b, "  %s more: call bearings for the rest.\n", plural(n, "item"))
		}
		n = 0
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "  ") && l != "  None." {
			n++
			continue
		}
		flush()
		b.WriteString(l + "\n")
	}
	flush()
	return b.String()
}

func clipLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return strings.ToValidUTF8(s[:n-3], "") + "..."
	}
	return s
}
