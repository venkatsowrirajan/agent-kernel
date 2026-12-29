package memory

import (
	"errors"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// ProposeTodo saves t as a proposed todo, as store.AddProposedTodo does,
// after the checks a note's text gets: it refuses an empty, oversized or
// secret-bearing text, and a stow past store.MaxStowItems.
func ProposeTodo(q store.Q, t store.ProposedTodo, now int64) (id int64, existing bool, err error) {
	if t.Text, err = CheckText(t.Text); err != nil {
		return 0, false, err
	}
	id, existing, err = store.AddProposedTodo(q, t, now)
	if errors.Is(err, store.ErrStowFull) {
		return 0, false, refuse("stow lane %s already saved %d items, the most one stow saves", t.LaneID,
			store.MaxStowItems)
	}
	return id, existing, err
}

// SaveWhereWeWere replaces captain session row session's where-we-were
// record with text, cleaned as a note's text is. It refuses an empty or
// secret-bearing text, or one over store.MaxWhereWeWere bytes.
func SaveWhereWeWere(q store.Q, session int64, text string, now int64) error {
	text = cleanText(text)
	switch {
	case text == "":
		return refuse("the where-we-were record is empty")
	case len(text) > store.MaxWhereWeWere:
		return refuse("the where-we-were record is %d bytes; keep it under %d", len(text), store.MaxWhereWeWere)
	case HasSecret(text):
		return refuse("the where-we-were record looks like it holds a secret (a token or private key); name " +
			"where the secret lives instead")
	}
	return store.SetWhereWeWere(q, session, text, now)
}
