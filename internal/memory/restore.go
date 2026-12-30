package memory

import (
	"errors"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Restore saves an archived note's text again in its scope, with its tier
// and until, under a new id. The old note stays archived. Unlike Add, it
// keeps the note's source, lane and corrects: the user's note comes back
// active, and a worker's comes back unreviewed and still the worker's, so it
// reaches a brief only once the user confirms it. It is the user's word, so
// a note they forgot or rejected may come back. A corrects that no longer
// names a live note a worker may correct is dropped, as Add drops it.
func Restore(q store.Q, now int64, id int64) (Result, error) {
	var res Result
	old, err := store.GetMemory(q, id) // follows an id merged into another
	if errors.Is(err, store.ErrNotFound) {
		return res, refuse("there is no note #%d", id)
	}
	if err != nil {
		return res, err
	}
	if old.Status != Archived {
		return res, refuse("note #%d isn't archived, so there is nothing to restore", old.ID)
	}
	return restore(q, now, old, nil)
}

// restore saves archived note old again. hit is the worker's note whose
// text matched it, or nil when the user restores it. A worker's hit isn't
// the user's word: the note comes back unreviewed and the worker's, even
// one the user wrote, so it reaches a brief only once the user confirms it.
// The worker's until and corrects, when it gives them, replace the old ones.
func restore(q store.Q, now int64, old *store.Memory, hit *Note) (Result, error) {
	var res Result
	text, err := CheckText(old.Text)
	if err != nil {
		return res, err
	}
	until, err := CheckUntil(old.Until)
	if err != nil {
		return res, err
	}
	if old.Scope == Workspace {
		if err := checkWorkspace(q, old.WorkspaceID); err != nil {
			return res, err
		}
	}
	repo := old.Repo
	if old.Scope == Repo {
		if repo, err = store.MemoryRepo(q, repo); err != nil {
			return res, err
		}
	}
	status, source, lane := Active, FromUser, old.LaneID
	// A worker note compaction replaced comes back confirmed when the user
	// restores it, so undoing a compaction leaves it as it was. Compaction
	// takes only active notes, so the user confirmed it, even one confirmed
	// before confirmed_at existed (ConfirmedAt 0).
	undo := hit == nil && old.Source == FromWorker && strings.HasPrefix(old.ArchiveReason, compactedInto)
	switch {
	case hit != nil || old.Source == FromWorker && !undo:
		status, source = Unreviewed, FromWorker
	case undo:
		source = FromWorker
	}
	if hit != nil && old.Source != FromWorker {
		lane = hit.LaneID
	}
	tier := old.Tier
	if tier == Pinned && source == FromWorker {
		tier = Aging // the user pinned it once confirmed, and pinning is theirs to do again
	}
	if hit != nil && hit.Until != "" {
		// The worker says when it stops holding now, which outranks the old label.
		tier, until = Perishable, hit.Until
	}
	tier, err = tierOf(old.Scope, tier, until, source)
	if err != nil {
		return res, err
	}
	var corrects int64
	if old.Corrects != 0 && source == FromWorker {
		c, err := store.GetMemory(q, old.Corrects) // follows a note merged since
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return res, err
		}
		if err == nil && c.Status != Archived && keyOf(c) == (key{old.Scope, repo, old.WorkspaceID}) && !Protected(c) {
			corrects = c.ID
		}
	}
	if hit != nil && hit.Corrects != 0 {
		corrects = hit.Corrects // Add checked it names a note the worker may correct
	}
	norm := Normalize(text)
	k := key{old.Scope, repo, old.WorkspaceID}
	same, err := find(q, k, norm, nil)
	if err != nil {
		return res, err
	}
	if same != nil {
		return res, refuse("that text is already note #%d, so there is nothing to restore", same.ID)
	}
	m := store.Memory{Scope: old.Scope, Repo: repo, Text: text, Norm: norm, Tier: tier, Until: until, Status: status,
		Source: source, LaneID: lane, Corrects: corrects, CreatedAt: now, ReinforcedAt: now, WorkspaceID: old.WorkspaceID,
		Category: old.Category}
	if undo {
		m.ConfirmedAt = old.ConfirmedAt
	}
	if err := store.InsertMemory(q, &m); err != nil {
		return res, err
	}
	if err := checkSize(q, &m); err != nil {
		return res, err
	}
	res.Note = m
	res.Dropped, res.Over, err = fit(q, now, k, []int64{m.ID})
	return res, err
}
