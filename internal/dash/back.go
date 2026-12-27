package dash

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// BackView is the brief "I'm back" shows, built from every field of
// captain.Brief so nothing in it is lost. It leads with one line of counts,
// then what waits on the user, open, and then each other section folded
// with its count, so the whole brief is there without reading it in one go.
type BackView struct {
	Away     string        // how long the user was away, "" when the brief can't say
	Summary  string        // the counts, such as "4 waiting on you, 3 landed, 1 stopped"
	Waiting  []BackItem    // what waits on the user, shown open
	Sections []BackSection // every other non-empty section, folded
}

// BackSection is one folded section of the brief. Exactly one of its lists
// is set.
type BackSection struct {
	ID    string // the fold's id, stable across briefs
	Title string
	Count int
	Items []BackItem
	Did   []BackDid
	Words []BackWords
	Todos []store.Todo
}

// BackItem is one brief item: its lane, when it happened and the kernel's
// full text, which can quote a worker's words.
type BackItem struct {
	captain.BriefItem
	Head string // the lane's title, else its id
	Sub  string // lane id, repo and state
	When string // the clock time, "" for none
}

// BackDid is one thing the captain did under the user's words.
type BackDid struct {
	store.AwayAction
	When string
}

// BackWords is one set of the user's away words, verbatim.
type BackWords struct {
	store.AwayMandate
	When string
}

// backKey tells a brief item apart, to leave out of a section the items
// "What waits on you" already shows.
type backKey struct {
	lane, kind, text string
	at, event        int64
}

func keyOf(it captain.BriefItem) backKey { return backKey{it.Lane, it.Kind, it.Text, it.At, it.Event} }

func backView(b *captain.Brief) BackView {
	v := BackView{}
	if len(b.Mandates) > 0 {
		v.Away = ago(b.Now, b.Mandates[0].At)
	}
	item := func(it captain.BriefItem) BackItem {
		bi := BackItem{BriefItem: it, Head: it.Title}
		var sub []string
		if it.Title != "" && it.Lane != "" {
			sub = append(sub, it.Lane)
		}
		if bi.Head == "" {
			bi.Head = it.Lane
		}
		if bi.Head == "" && it.Event != 0 {
			bi.Head = fmt.Sprintf("Event %d", it.Event)
		}
		if it.Repo != "" {
			sub = append(sub, filepath.Base(it.Repo))
		}
		if it.State != "" {
			sub = append(sub, it.State)
		}
		bi.Sub = strings.Join(sub, " · ")
		if it.At != 0 {
			bi.When = clock(b.Now, it.At)
		}
		return bi
	}
	// Away, the brief gathers what waits on the user in Waiting. Otherwise
	// the questions and open items are what waits.
	waiting := b.Waiting
	if len(b.Mandates) == 0 {
		waiting = append(append(append([]captain.BriefItem{}, b.Questions...), b.Open...), b.Replies...)
	}
	shown := map[backKey]bool{}
	for _, it := range waiting {
		shown[keyOf(it)] = true
		v.Waiting = append(v.Waiting, item(it))
	}
	var counts []string
	count := func(n int, one, many string) {
		if n == 1 {
			counts = append(counts, "1 "+one)
		} else if n > 1 {
			counts = append(counts, fmt.Sprintf("%d %s", n, many))
		}
	}
	count(len(v.Waiting), "waiting on you", "waiting on you")
	// A judgement call is an action with a reason, which the decide preset
	// allows. It gets its own section, for the user to review or reverse.
	did := BackSection{ID: "bk-did", Title: "What the captain did under your words"}
	calls := BackSection{ID: "bk-calls", Title: "Judgement calls you delegated"}
	for _, a := range b.AwayActions {
		s := &did
		if a.Reason != "" {
			s = &calls
		}
		s.Did = append(s.Did, BackDid{AwayAction: a, When: clock(b.Now, a.At)})
		s.Count++
	}
	for _, s := range []BackSection{did, calls} {
		if s.Count > 0 {
			v.Sections = append(v.Sections, s)
		}
	}
	count(did.Count, "done under your words", "done under your words")
	count(calls.Count, "judgement call", "judgement calls")
	add := func(id, title, one, many string, items []captain.BriefItem) {
		s := BackSection{ID: id, Title: title}
		for _, it := range items {
			if !shown[keyOf(it)] {
				s.Items = append(s.Items, item(it))
			}
		}
		if s.Count = len(s.Items); s.Count > 0 {
			v.Sections = append(v.Sections, s)
			count(s.Count, one, many)
		}
	}
	add("bk-landed", "Landed", "landed", "landed", b.Landed)
	add("bk-stopped", "Stopped", "stopped", "stopped", b.Stopped)
	add("bk-questions", "Other questions", "other question", "other questions", b.Questions)
	add("bk-open", "Other open items", "other open item", "other open items", b.Open)
	add("bk-replies", "PR replies the kernel couldn't post", "unposted PR reply", "unposted PR replies", b.Replies)
	add("bk-running", "Running now", "running", "running", b.Running)
	add("bk-answered", "Answered", "answered", "answered", b.Answered)
	add("bk-judged", "The kernel's judge decided", "judge decision", "judge decisions", b.Judged)
	add("bk-page", "You, from the dashboard", "from the dashboard", "from the dashboard", b.Dashboard)
	add("bk-side", "Problems workers noticed outside their tasks", "side finding", "side findings", b.SideFindings)
	if n := len(b.Todos); n > 0 {
		v.Sections = append(v.Sections, BackSection{ID: "bk-todos", Title: "Open captain todos", Count: n, Todos: b.Todos})
		count(n, "open todo", "open todos")
	}
	if n := len(b.Mandates); n > 0 {
		s := BackSection{ID: "bk-words", Title: "Your words", Count: n}
		for _, m := range b.Mandates {
			s.Words = append(s.Words, BackWords{AwayMandate: m, When: clock(b.Now, m.At)})
		}
		v.Sections = append(v.Sections, s)
	}
	v.Summary = strings.Join(counts, ", ")
	return v
}
