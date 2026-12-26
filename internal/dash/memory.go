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
	ms, err := store.ListMemory(q, store.MemoryFilter{})
	if err != nil {
		return nil, err
	}
	var unrev, user, archived []store.Memory
	repos := map[string][]store.Memory{}
	for i := range ms {
		m := ms[i]
		memory.Clean(&m)
		if m.Status != memory.Archived {
			if why := memory.Expired(&m, now); why != "" {
				m.Status, m.ArchiveReason, m.ArchivedAt = memory.Archived, why, now
			}
		}
		switch {
		case m.Status == memory.Archived:
			archived = append(archived, m)
		case m.Status == memory.Unreviewed:
			unrev = append(unrev, m)
		case m.Scope == memory.User:
			user = append(user, m)
		default:
			repos[m.Repo] = append(repos[m.Repo], m)
		}
	}
	n := &Notes{ArchivedTotal: len(archived)}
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
			g.Notes = append(g.Notes, noteRow(&ms[i], now))
		}
		n.Groups = append(n.Groups, g)
	}
	group("Unreviewed, from workers", "unreviewed", unrev, 0)
	group("Your notes", "you", user, memory.UserBudget)
	keys := make([]string, 0, len(repos))
	for k := range repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		group(k, "repo:"+k, repos[k], memory.RepoBudget)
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
		act(VerbRevise, "Revise", ActRevise)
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

// staleNote is the guard's refusal.
type staleNote struct{ id int64 }

func (e staleNote) Error() string { return fmt.Sprintf("note %d changed since you looked", e.id) }

// MaxActionBody bounds a memory action's form: a revised note is at most
// memory.MaxText bytes, escaped.
const MaxActionBody = 16 << 10

// memoryAction runs one memory call in one write transaction, behind the
// stale guard. It answers 303 to the Memory tab, or 409 with the refusal.
// Seam: phase 4's shared action helper will own the POST checks (done by
// ServeHTTP) and the redirect; this keeps only what is memory's own.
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
	at := id
	err = s.cfg.Write(func(tx *sql.Tx) error {
		if err := store.CheckSchemaGen(tx); err != nil {
			return err
		}
		if _, err := memory.Curate(tx, now); err != nil {
			return err
		}
		m, err := store.GetMemory(tx, id)
		if errors.Is(err, store.ErrNotFound) {
			return staleNote{id}
		}
		if err != nil {
			return err
		}
		if noteHash(m) != hash {
			return staleNote{id}
		}
		ids := []int64{id}
		switch verb {
		case VerbConfirm:
			_, err = memory.Confirm(tx, now, ids, "")
		case VerbForget:
			_, err = memory.Forget(tx, now, ids, "")
		case VerbRevise:
			var res memory.Result
			res, err = memory.Revise(tx, now, ids, text, "", "")
			at = res.Note.ID
		case VerbRestore:
			var res memory.Result
			res, err = memory.Restore(tx, now, id)
			at = res.Note.ID
		}
		return err
	})
	var sn staleNote
	switch {
	case errors.As(err, &sn), memory.IsRefused(err):
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, err.Error())
	case err != nil:
		http.Error(w, "ak dash couldn't change the note: "+strings.TrimSpace(err.Error()), http.StatusInternalServerError)
	default:
		http.Redirect(w, r, "/memory#note-"+strconv.FormatInt(at, 10), http.StatusSeeOther)
	}
}
