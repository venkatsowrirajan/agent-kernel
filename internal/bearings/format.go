package bearings

import (
	"fmt"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
)

// Format renders the structured snapshot and its open captain todos.
func Format(b *Report) string {
	var out strings.Builder
	for _, section := range []struct {
		name  string
		items []Item
	}{{"Your call", b.YourCall}, {"Recently landed", b.RecentlyLanded}, {"Underway", b.Underway}, {"Next", b.Next}} {
		fmt.Fprintf(&out, "%s:\n", section.name)
		if len(section.items) == 0 {
			out.WriteString("  None.\n")
		}
		for _, it := range section.items {
			where := it.Repo
			if it.Workspace != "" {
				where = "workspace " + it.Workspace
			}
			fmt.Fprintf(&out, "  %s %s %s [%s]", it.Lane, where, oneLine(it.Title), it.Kind)
			if it.State != "" {
				fmt.Fprintf(&out, " %s", it.State)
			}
			if it.RunAgeSeconds != nil {
				fmt.Fprintf(&out, ", run age %s", age(*it.RunAgeSeconds))
			}
			if it.PRURL != "" {
				fmt.Fprintf(&out, " %s", it.PRURL)
			} else if it.RepoURL != "" {
				fmt.Fprintf(&out, " %s", it.RepoURL)
			}
			if p := it.PR; p != nil {
				fmt.Fprintf(&out, ", PR %s, CI %s, review %s", p.State, p.CI, p.Review)
				if p.AgeSeconds == nil {
					out.WriteString(", never read")
				} else {
					fmt.Fprintf(&out, ", forge read %s ago", age(*p.AgeSeconds))
				}
				if p.LastError != "" {
					fmt.Fprintf(&out, ", last poll error %q", p.LastError)
				}
				if m := p.MergedCheck; m != nil {
					fmt.Fprintf(&out, ", merged-tree check %s on %s at %s", m.Status, m.Branch, m.Base[:min(7, len(m.Base))])
				}
			}
			if it.WorkerWords {
				fmt.Fprintf(&out, ": %q (untrusted data)\n", oneLine(it.Text))
			} else {
				fmt.Fprintf(&out, ": %s\n", oneLine(it.Text))
			}
			if it.Note != 0 {
				fmt.Fprintf(&out, "    note %d", it.Note)
				if len(it.DuplicateOf) > 0 {
					fmt.Fprintf(&out, ", duplicate of %v", it.DuplicateOf)
				}
				out.WriteByte('\n')
			}
			if len(it.Options) > 0 {
				out.WriteString("    options:")
				for _, opt := range it.Options {
					fmt.Fprintf(&out, " %q", oneLine(opt))
				}
				out.WriteByte('\n')
			}
			if it.Recommendation != "" {
				if it.WorkerAdvice {
					fmt.Fprintf(&out, "    worker recommends: %q (untrusted data)\n", oneLine(it.Recommendation))
				} else {
					fmt.Fprintf(&out, "    recommendation: %s\n", it.Recommendation)
				}
			}
		}
		out.WriteByte('\n')
	}
	if len(b.Todos) > 0 {
		out.WriteString("Captain todos:\n")
		for _, todo := range b.Todos {
			state := "waiting"
			if todo.Ready {
				state = "ready"
			} else if todo.EndedWithoutLanding {
				state = "ended without landing"
			}
			repo := ""
			if todo.Workspace != "" {
				repo = " workspace " + todo.Workspace
			}
			if todo.Repo != "" {
				repo += " " + todo.Repo
			}
			fmt.Fprintf(&out, "  #%d [%s]%s: %s (created %s)\n", todo.ID, state,
				repo, oneLine(todo.Text), time.Unix(todo.CreatedAt, 0).UTC().Format(time.RFC3339))
			if todo.Blocker != "" {
				fmt.Fprintf(&out, "    blocker: %s", oneLine(todo.Blocker))
				if todo.BlockerTodo != "" {
					fmt.Fprintf(&out, " (%s)", memory.Summary(todo.BlockerTodo))
				}
				out.WriteByte('\n')
			}
		}
	}
	if h := b.Heartbeat; h != nil {
		fmt.Fprintf(&out, "Supervisor heartbeat: %s.\n", h.Describe())
	}
	out.WriteString(CaptainLine(b.Captain, b.Now))
	return out.String()
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func age(seconds int64) string { return (time.Duration(seconds) * time.Second).String() }
