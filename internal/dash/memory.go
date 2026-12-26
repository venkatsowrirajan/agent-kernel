package dash

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ArchivedShown is how many archived notes the Memory tab lists, newest
// first, as list_memory does.
const ArchivedShown = 30

// Notes is the Memory tab: every note as the next curate would leave it,
// apart from what budgets would archive.
type Notes struct {
	Groups        []NoteGroup // unreviewed, then yours, then each repo's
	Archived      NoteGroup
	ArchivedTotal int
}

// NoteGroup is one section of the tab. Filter names the chip that shows it.
type NoteGroup struct {
	Title, Filter string
	Budget        string // how much of the scope's budget its notes take, "" for none
	Notes         []MemoryRow
}

// MemoryRow is one note. A worker's words render only quoted.
type MemoryRow struct {
	ID               int64
	Text             Text
	Tier, Until      string
	Stale            bool // aging, and due a check that it still holds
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
	var unrev, user []store.Memory
	repos := map[string][]store.Memory{}
	live := map[int64]*store.Memory{}
	for i := range ms {
		m := ms[i]
		memory.Clean(&m)
		if m.Status != memory.Archived {
			if why := memory.Expired(&m, now); why != "" {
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
		case m.Scope == memory.User:
			user = append(user, m)
		default:
			repos[m.Repo] = append(repos[m.Repo], m)
		}
	}
	n := &Notes{ArchivedTotal: total}
	group := func(title, filter string, ms []store.Memory, budget int) {
		if len(ms) == 0 {
			return
		}
		memory.Order(ms)
		g := NoteGroup{Title: title, Filter: filter}
		if budget > 0 {
			g.Budget = fmt.Sprintf("%d of %d bytes", memory.Size(ms), budget)
		}
		for i := range ms {
			r := noteRow(&ms[i], now)
			if c := live[r.Corrects]; ms[i].Status == memory.Unreviewed && c != nil && !memory.Protected(c) {
				r.ArchivesCorrected = true
			}
			g.Notes = append(g.Notes, r)
		}
		n.Groups = append(n.Groups, g)
	}
	group("Unreviewed, from workers", "unreviewed", unrev, 0)
	env, err := memory.BudgetsFor(q, "")
	if err != nil {
		return nil, err
	}
	group("Your notes", "you", user, env.User)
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
		group(k, "repo:"+k, repos[k], b.Repo)
	}
	sort.SliceStable(archived, func(i, j int) bool { return archived[i].ArchivedAt > archived[j].ArchivedAt })
	n.Archived = NoteGroup{Title: "Archived", Filter: "archived"}
	for i := range archived[:min(len(archived), ArchivedShown)] {
		n.Archived.Notes = append(n.Archived.Notes, noteRow(&archived[i], now))
	}
	return n, nil
}

func noteRow(m *store.Memory, now int64) MemoryRow {
	r := MemoryRow{ID: m.ID, Text: Text{Kernel: m.Text}, Tier: m.Tier, Until: m.Until, Stale: memory.Stale(m, now),
		Worker: m.Source == memory.FromWorker, Lane: m.LaneID, Corrects: m.Corrects, Saved: daysAgo(now, m.CreatedAt),
		Confirmed: daysAgo(now, m.ReinforcedAt), Hash: noteHash(m)}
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
		if r.Stale {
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
	stale, gone := false, ""
	err = s.cfg.Write(func(tx *sql.Tx) error {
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
		said, err = runMemory(tx, now, verb, id, text, curated)
		return err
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
		if _, err := memory.Forget(tx, now, []int64{id}, ""); err != nil {
			return nil, err
		}
		said = append(said, fmt.Sprintf("Archived note %d. Restore brings it back from the Archived filter.", id))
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
