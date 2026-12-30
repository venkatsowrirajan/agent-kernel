package dash

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// ArchivedShown is how many archived notes the Memory tab lists, newest
// first, as list_memory does.
const ArchivedShown = 30

// Notes is the Memory tab: every note as the next curate would leave it,
// apart from what budgets would archive.
type Notes struct {
	Groups        []NoteGroup // unreviewed, then yours, then each workspace's, then each repo's
	Archived      NoteGroup
	ArchivedTotal int
	// DefaultRepo is the repo the picker shows first: the one with the most
	// notes fresh from workers, else the first.
	DefaultRepo string
}

// Repos is the repos' groups, which share one fold and a picker.
func (n *Notes) Repos() []NoteGroup {
	var out []NoteGroup
	for _, g := range n.Groups {
		if g.Repo != "" {
			out = append(out, g)
		}
	}
	return out
}

// NoteGroup is one section of the tab. Filter names it for the script.
type NoteGroup struct {
	Title, Filter string
	Repo, Host    string // a repo's key and the host its title leaves out, "" for other groups
	Budget        string // how much of the scope's budget its notes take, "" for none
	Meter         int    // that share in 5 percent steps, 0 to 20, for the meter's class
	Notes         []MemoryRow
}

// Tone is the section's colour: purple for workers' notes waiting on you,
// violet for yours, and grey for a repo's, or amber when one of its notes
// is due a review.
func (g NoteGroup) Tone() string {
	switch g.Filter {
	case "unreviewed":
		return "purple"
	case "you":
		return "violet"
	}
	for _, r := range g.Notes {
		if r.Review {
			return "amber"
		}
	}
	return "grey"
}

// Hello is the line under the title: how many notes briefs draw on, and
// how many workers' notes wait for you.
func (n *Notes) Hello() string {
	live, fresh := 0, 0
	for _, g := range n.Groups {
		for _, r := range g.Notes {
			if r.New {
				fresh++
			} else {
				live++
			}
		}
	}
	if live+fresh == 0 {
		return ""
	}
	s := "Briefs draw on " + strconv.Itoa(live) + " notes."
	if live == 1 {
		s = "Briefs draw on 1 note."
	}
	switch {
	case fresh == 1:
		s += " 1 fresh from a worker waits for you."
	case fresh > 1:
		s += " " + strconv.Itoa(fresh) + " fresh from workers wait for you."
	}
	return s
}

// meter is size's share of budget in 5 percent steps, rounded, at most 20.
func meter(size, budget int) int {
	if budget <= 0 {
		return 0
	}
	return min(20, (size*40+budget)/(2*budget))
}

// MemoryRow is one note. A worker's words render only quoted.
type MemoryRow struct {
	ID               int64
	Text             Text
	Tier, Until      string
	Review           bool // pinned, and due your review
	New              bool // unreviewed: a worker's note waiting for you
	Scope            string
	Worker           bool
	Lane             string
	Corrects         int64
	Saved, Confirmed string // how many days ago
	Archived         string // why and when, for an archived note
	Hash             string // the stale guard: text, status and tier
	Actions          []NoteAction
	Revise           bool // whether Revise is one of them
	// ArchivesCorrected says confirming it archives the note it corrects,
	// which holds only while that note is live and not the user's or pinned.
	ArchivesCorrected bool
}

// Tone is the card's colour: purple for a worker's note waiting on you,
// amber when due a review, violet when pinned, and grey otherwise.
func (r MemoryRow) Tone() string {
	switch {
	case r.Archived != "":
		return "grey"
	case r.New:
		return "purple"
	case r.Review:
		return "amber"
	case r.Tier == memory.Pinned:
		return "violet"
	}
	return "grey"
}

// Chip is the one word on the card's face for its state.
func (r MemoryRow) Chip() string {
	switch {
	case r.Archived != "":
		return "Archived"
	case r.New:
		return "New"
	case r.Review:
		return "Due a review"
	case r.Tier == memory.Pinned:
		return "Pinned"
	case r.Tier == memory.Perishable:
		return "Perishable"
	}
	return "Aging"
}

// Status is the face's one status line: the id, when it was last
// confirmed (or where a new note came from, or why it was archived), and
// whose words it is.
func (r MemoryRow) Status() string {
	parts := []string{"#" + strconv.FormatInt(r.ID, 10)}
	switch {
	case r.Archived != "":
		parts = append(parts, "archived: "+r.Archived)
	case r.New:
		if r.Lane != "" {
			parts = append(parts, "from "+r.Lane)
		}
		parts = append(parts, "saved "+r.Saved)
	default:
		parts = append(parts, "confirmed "+r.Confirmed)
	}
	if r.Worker {
		parts = append(parts, "a worker's words")
	} else {
		parts = append(parts, "your words")
	}
	return strings.Join(parts, " · ")
}

// NoteAction is one button. Verb is what the page posts.
type NoteAction struct {
	Verb, Label string
	Risk        Bar
}

// Memory verbs the page posts.
const (
	VerbConfirm = "confirm"
	VerbRevise  = "revise"
	VerbForget  = "forget"
	VerbRestore = "restore"
)

// noteHash is the stale guard's hash. It skips reinforced_at, which moves
// when a worker uses the note without changing anything the page shows.
// noteCard hashes the same way for the Decisions tab.
func noteHash(m *store.Memory) string {
	sum := sha256.Sum256([]byte(m.Text + "\x00" + m.Status + "\x00" + m.Tier))
	return hex.EncodeToString(sum[:8])
}

func notesOf(q store.Q, now int64) (*Notes, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{Statuses: []string{memory.Active, memory.Unreviewed}})
	if err != nil {
		return nil, err
	}
	// Only the newest archived notes show, so only they are read.
	archived, total, err := store.RecentArchivedMemory(q, ArchivedShown)
	if err != nil {
		return nil, err
	}
	for i := range archived {
		memory.Clean(&archived[i])
	}
	wss, err := store.ListWorkspaces(q)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	for _, w := range wss {
		names[w.ID] = w.Name
	}
	var unrev, user []store.Memory
	repos, fresh := map[string][]store.Memory{}, map[string]int{}
	shared := map[int64][]store.Memory{}
	clock, err := memory.NewClock(q, now, ms)
	if err != nil {
		return nil, err
	}
	live := map[int64]*store.Memory{}
	for i := range ms {
		m := ms[i]
		memory.Clean(&m)
		if m.Status != memory.Archived {
			if why := clock.Expired(&m); why != "" {
				m.Status, m.ArchiveReason, m.ArchivedAt = memory.Archived, why, now
			}
		}
		if m.Status != memory.Archived {
			live[m.ID] = &ms[i]
		}
		switch {
		case m.Status == memory.Archived: // its time is up, and the next curate archives it
			archived = append(archived, m)
			total++
		case m.Status == memory.Unreviewed:
			unrev = append(unrev, m)
			if m.Scope == memory.Repo {
				fresh[m.Repo]++
			}
		case m.Scope == memory.User:
			user = append(user, m)
		case m.Scope == memory.Workspace:
			shared[m.WorkspaceID] = append(shared[m.WorkspaceID], m)
		default:
			repos[m.Repo] = append(repos[m.Repo], m)
		}
	}
	n := &Notes{ArchivedTotal: total}
	group := func(g NoteGroup, ms []store.Memory, budget int) {
		if len(ms) == 0 {
			return
		}
		memory.Order(ms)
		if budget > 0 {
			size := memory.Size(ms)
			g.Budget = fmt.Sprintf("%d of %d bytes", size, budget)
			g.Meter = meter(size, budget)
		}
		for i := range ms {
			r := noteRow(&ms[i], now, names)
			if c := live[r.Corrects]; ms[i].Status == memory.Unreviewed && c != nil && !memory.Protected(c) {
				r.ArchivesCorrected = true
			}
			g.Notes = append(g.Notes, r)
		}
		n.Groups = append(n.Groups, g)
	}
	group(NoteGroup{Title: "Fresh from workers", Filter: "unreviewed"}, unrev, 0)
	env, err := memory.BudgetsFor(q, "")
	if err != nil {
		return nil, err
	}
	group(NoteGroup{Title: "Your notes", Filter: "you"}, user, env.User)
	ids := make([]int64, 0, len(shared))
	for id := range shared {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		group(NoteGroup{Title: "workspace " + names[id], Filter: "workspace:" + names[id]}, shared[id], env.Workspace)
	}
	keys := make([]string, 0, len(repos))
	for k := range repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b, err := memory.BudgetsFor(q, k)
		if err != nil {
			return nil, err
		}
		name, host := RepoName(k)
		group(NoteGroup{Title: name, Filter: "repo:" + k, Repo: k, Host: host}, repos[k], b.Repo)
		if n.DefaultRepo == "" || fresh[k] > fresh[n.DefaultRepo] {
			n.DefaultRepo = k
		}
	}
	sort.SliceStable(archived, func(i, j int) bool { return archived[i].ArchivedAt > archived[j].ArchivedAt })
	n.Archived = NoteGroup{Title: "Archived", Filter: "archived"}
	for i := range archived[:min(len(archived), ArchivedShown)] {
		n.Archived.Notes = append(n.Archived.Notes, noteRow(&archived[i], now, names))
	}
	return n, nil
}

// RepoName is how the page names a repo key: owner/repo, with the host
// apart for a tooltip. A key that isn't host/owner/repo, like a checkout's
// path, stays whole.
func RepoName(key string) (name, host string) {
	host, rest, ok := strings.Cut(key, "/")
	if !ok || !strings.Contains(host, ".") || !strings.Contains(rest, "/") {
		return key, ""
	}
	return rest, host
}

// noteRow is m as the page shows it. names maps workspace ids to names.
func noteRow(m *store.Memory, now int64, names map[int64]string) MemoryRow {
	r := MemoryRow{ID: m.ID, Text: Text{Kernel: m.Text}, Tier: m.Tier, Until: m.Until, Review: memory.Review(m, now),
		Worker: m.Source == memory.FromWorker, Lane: m.LaneID, Corrects: m.Corrects, Saved: daysAgo(now, m.CreatedAt),
		Confirmed: daysAgo(now, m.ReinforcedAt), Hash: noteHash(m), New: m.Status == memory.Unreviewed}
	r.Scope, _ = RepoName(m.Repo)
	switch m.Scope {
	case memory.User:
		r.Scope = "yours, in every repo"
	case memory.Workspace:
		r.Scope = "workspace " + names[m.WorkspaceID]
	}
	if r.Worker {
		r.Text = Text{Quote: m.Text, Who: ByWorker}
	}
	act := func(verb, label, kind string) { r.Actions = append(r.Actions, NoteAction{verb, label, RiskOf(kind)}) }
	switch m.Status {
	case memory.Archived:
		r.Archived = m.ArchiveReason + ", " + daysAgo(now, m.ArchivedAt)
		if r.Worker {
			act(VerbRestore, "Restore", ActRestoreWorkerNote)
		} else {
			act(VerbRestore, "Restore", ActRestoreNote)
		}
	case memory.Unreviewed:
		act(VerbConfirm, "Confirm", ActConfirmWorkerNote)
		act(VerbRevise, "Revise", ActReviseWorkerNote)
		act(VerbForget, "Forget", ActForget)
		r.Revise = true
	default:
		if r.Review {
			act(VerbConfirm, "Confirm", ActConfirmNote)
		}
		act(VerbRevise, "Revise", ActRevise)
		act(VerbForget, "Forget", ActForget)
		r.Revise = true
	}
	return r
}

// daysAgo is in days, so the page changes only when a day passes.
func daysAgo(now, t int64) string {
	switch d := (now - t) / 86400; {
	case d <= 0:
		return "today"
	case d == 1:
		return "yesterday"
	default:
		return strconv.FormatInt(d, 10) + " days ago"
	}
}

// refusal is the page's own refusal of an action, like the stale guard's.
type refusal string

func (e refusal) Error() string { return string(e) }

// UndoHeader carries a forgotten note's hash as archived, for Undo's
// restore.
const UndoHeader = "X-Ak-Undo"

// HashHeader carries the acted-on note's hash after the action. The page
// keeps the note's card waiting for a refetch only when the hash moved,
// since a refetch can't show it otherwise.
const HashHeader = "X-Ak-Hash"

// MaxActionBody bounds a memory action's form: a revised note is at most
// memory.MaxText bytes, escaped.
const MaxActionBody = 16 << 10

// memoryAction runs one memory call in one write transaction, behind the
// stale guard. It answers 200 with what the call did, including any notes
// it archived to keep a scope in budget or because a confirmed note
// corrects them, or 409 with the refusal (412 when the stale guard refused
// it). The stream then refreshes the page. Seam: phase 4's shared action
// helper will own the POST checks (done by ServeHTTP); this keeps only
// what is memory's own.
func (s *Server) memoryAction(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Write == nil {
		http.Error(w, "this ak dash can't change notes", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxActionBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	verb, hash, text := r.PostForm.Get("verb"), r.PostForm.Get("hash"), r.PostForm.Get("text")
	id, err := strconv.ParseInt(r.PostForm.Get("note"), 10, 64)
	if err != nil || id <= 0 || hash == "" {
		http.Error(w, "an action names a note and its hash", http.StatusBadRequest)
		return
	}
	switch verb {
	case VerbConfirm, VerbRevise, VerbForget, VerbRestore:
	default:
		http.Error(w, "unknown memory action", http.StatusBadRequest)
		return
	}
	now := s.cfg.Now().Unix()
	var said []string
	stale, gone, after := false, "", ""
	err = s.write(func(tx *sql.Tx) error {
		if err := store.CheckSchemaGen(tx); err != nil {
			return err
		}
		curated, err := memory.Curate(tx, now)
		if err != nil {
			return err
		}
		m, err := store.GetMemory(tx, id)
		if errors.Is(err, store.ErrNotFound) {
			return refusal(fmt.Sprintf("there is no note %d", id))
		}
		if err != nil {
			return err
		}
		if noteHash(m) != hash {
			// The page doesn't model the unreviewed budget's trim, so the
			// curate above can archive the very note you acted on. Keep that
			// curate and say so, or every later try would be refused too.
			for _, c := range curated {
				if c.ID == m.ID {
					lines := []string{fmt.Sprintf("note %d was archived just now (%s).", id, c.ArchiveReason)}
					for _, o := range curated {
						if o.ID != m.ID {
							lines = append(lines, fmt.Sprintf("Archived note %d (%s).", o.ID, o.ArchiveReason))
						}
					}
					gone = strings.Join(lines, "\n")
					return nil
				}
			}
			stale = true
			return refusal(fmt.Sprintf("note %d changed since you looked", id))
		}
		if said, err = runMemory(tx, now, verb, id, text, curated); err != nil {
			return err
		}
		// The captain's watch hears of it as news.
		did := supervisor.DashMemory{Verb: verb, Note: id, Text: m.Text}
		if verb == VerbRevise {
			did.Text = text
		}
		if _, err := store.InsertDoneEvent(tx, now, store.NewEvent{Source: supervisor.SourceDash,
			Type: supervisor.DashMemoryType, LaneID: m.LaneID, DedupKey: fmt.Sprintf("dashmem:%s:%d:%s", verb, id, hash),
			Payload: did}, "applied"); err != nil {
			return err
		}
		if m, err = store.GetMemory(tx, id); err != nil {
			return err
		}
		after = noteHash(m)
		return nil
	})
	if err == nil && gone != "" {
		err = refusal(gone)
	}
	var rf refusal
	switch {
	case errors.As(err, &rf), memory.IsRefused(err):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		code := http.StatusConflict
		if stale {
			code = http.StatusPreconditionFailed // the script offers to re-base a draft
		}
		w.WriteHeader(code)
		fmt.Fprint(w, err.Error())
	case err != nil:
		http.Error(w, "ak dash couldn't change the note: "+strings.TrimSpace(err.Error()), http.StatusInternalServerError)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set(HashHeader, after)
		if verb == VerbForget {
			// Undo restores the note just archived, behind the same
			// guard, so it needs that note's hash as archived.
			w.Header().Set(UndoHeader, after)
		}
		fmt.Fprint(w, strings.Join(said, "\n"))
	}
}

// runMemory makes one memory call and says what it did, as the CLI's
// replies do, after the notes curated archived on the way in.
func runMemory(tx *sql.Tx, now int64, verb string, id int64, text string, curated []store.Memory) ([]string, error) {
	var said []string
	archived := func(ms []store.Memory) {
		for _, m := range ms {
			said = append(said, fmt.Sprintf("Archived note %d (%s).", m.ID, m.ArchiveReason))
		}
	}
	// Only unreviewed notes are archived for a budget. Confirmed notes over
	// theirs all stay, and the user should know.
	budget := func(r memory.Result) {
		archived(r.Dropped)
		if o := r.Over; o != nil {
			said = append(said, fmt.Sprintf("The %s is now %d bytes, %d over its %d-byte budget. Every note is kept. "+
				"Revise notes that overlap, or forget ones that no longer hold.", o.Name(), o.Size, o.Over(), o.Budget))
		}
	}
	archived(curated)
	// A confirmed correction archives the note it names, unless that one
	// is protected. Then both stand, and the user should know.
	stands := func(by, wrong int64) error {
		m, err := store.GetMemory(tx, wrong)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		case m.Status != memory.Archived:
			said = append(said, fmt.Sprintf("Note %d says note %d is wrong, and note %d still stands. Forget it if you agree.",
				by, wrong, wrong))
		}
		return nil
	}
	switch verb {
	case VerbConfirm:
		rs, err := memory.Confirm(tx, now, []int64{id}, "")
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			said = append(said, fmt.Sprintf("Confirmed note %d.", r.Note.ID))
			archived(r.Archived)
			budget(r)
			if r.Note.Corrects != 0 {
				if err := stands(r.Note.ID, r.Note.Corrects); err != nil {
					return nil, err
				}
			}
		}
	case VerbForget:
		if _, err := memory.Forget(tx, now, []int64{id}, "", memory.ByUser); err != nil {
			return nil, err
		}
		said = append(said, fmt.Sprintf("Archived note %d. Restore brings it back from the Archived notes.", id))
	case VerbRevise:
		res, err := memory.Revise(tx, now, []int64{id}, text, "", "")
		if err != nil {
			return nil, err
		}
		said = append(said, fmt.Sprintf("Saved note %d.", res.Note.ID))
		archived(res.Archived)
		budget(res)
		for _, old := range res.Archived {
			if old.Corrects != 0 && old.ReplacedBy == res.Note.ID {
				if err := stands(old.ID, old.Corrects); err != nil {
					return nil, err
				}
			}
		}
	case VerbRestore:
		res, err := memory.Restore(tx, now, id)
		if err != nil {
			return nil, err
		}
		said = append(said, fmt.Sprintf("Restored note %d as note %d.", id, res.Note.ID))
		if res.Note.Status == memory.Unreviewed {
			// It doesn't count against the confirmed notes' budget yet.
			said = append(said, "It's still a worker's note, so it reaches a brief only once you confirm it.")
			archived(res.Dropped)
		} else {
			budget(res)
		}
	}
	return said, nil
}
