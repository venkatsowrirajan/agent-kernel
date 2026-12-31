package supervisor

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// recordAttention records a new item and, when the supervisor has a notify
// command, its outbox note in the same transaction, so a crash can't leave
// an item recorded and never sent. A held item's note waits as held. A
// notify_failed item gets no note: it would go out through the command that
// just failed. Nor does a dash_action item: the user took that action
// themselves, so it's news only to the captain.
func (sv *Supervisor) recordAttention(it AttentionItem, modes map[int64]store.Presence) error {
	laneID := ""
	if it.Lane != nil {
		laneID = it.Lane.ID
	} else if it.Outbox != nil {
		laneID = it.Outbox.LaneID
	}
	return sv.S.Tx(func(tx *sql.Tx) error {
		id, added, err := store.RecordAttention(tx, sv.now(), it.Key, laneID, it.Kind, GroupOf(it))
		// On the first start of an old database the notifier isn't running
		// yet, so what's open then is recorded without a note.
		if err != nil || !added || sv.notify == nil || it.Kind == AttnNotifyFailed || it.News != nil {
			return err
		}
		it.ID = id
		body, err := json.Marshal(it.Note())
		if err != nil {
			return err
		}
		state := store.NotePending
		if it.Held(store.ModeIn(modes, it.Workspace())) {
			state = store.NoteHeld
		}
		_, _, err = store.EnqueueNote(tx, sv.now(), store.OutboxRow{Key: it.Key, AttentionID: id,
			WorkspaceID: it.Workspace(), LaneID: laneID, Kind: it.Kind, Body: string(body), State: state})
		return err
	})
}

// dispatchNotes records the result of a finished send, then hands the next
// due note to the notifier. A note whose attention item closed before its
// turn is expired instead: an answered question isn't news any more. open
// is the keys of the items open at the last noteAttention.
func (sv *Supervisor) dispatchNotes() error {
	n := sv.notify
	if n == nil {
		return nil
	}
	if err := sv.recordSend(false); err != nil || n.busy() || sv.openKeys == nil {
		return err
	}
	for {
		r, err := store.NextDueNote(sv.S.DB, sv.now())
		if err != nil || r == nil {
			return err
		}
		if !sv.openKeys[r.Key] {
			if err := store.ExpireNote(sv.S.DB, r.ID, sv.now()); err != nil {
				return err
			}
			continue
		}
		// Durable before the command starts, so a crash mid-send leaves it
		// sending, and the next start marks it unknown instead of sending it
		// again.
		if err := store.StartNote(sv.S.DB, r.ID, sv.now()); err != nil {
			return err
		}
		r.State, r.Attempts = store.NoteSending, r.Attempts+1
		n.send(*r)
		return nil
	}
}

// recordSend records the result of the send in flight, if it finished, or
// waits for it when wait is set.
func (sv *Supervisor) recordSend(wait bool) error {
	n := sv.notify
	d := n.result(wait)
	if d == nil {
		return nil
	}
	state, err := store.FinishNote(sv.S.DB, d.id, sv.now(), d.res, sv.cfg.NotifyAttempts, sv.cfg.NotifyBackoffMax)
	if err != nil {
		return fmt.Errorf("note %d: %w", d.id, err)
	}
	if state != store.NoteSent {
		sv.logf("notify: note %d is %s: %s", d.id, state, d.res.Err)
	}
	n.recorded()
	return nil
}

// stopNotify stops the notifier and records how its last send ended.
func (sv *Supervisor) stopNotify() {
	sv.notify.stop()
	if err := sv.recordSend(true); err != nil {
		sv.logf("notify: %v", err)
	}
}

// notifyDone is the channel a finished send's result arrives on, or nil
// when there is no notifier or nothing is in flight.
func (sv *Supervisor) notifyDone() <-chan noteDone {
	if n := sv.notify; n != nil && n.busy() && n.got == nil {
		return n.results
	}
	return nil
}

// resendNote puts a failed or unknown note back to be sent on a later tick,
// with a fresh attempt budget, and audits it on the note's lane as a
// redrive is.
func (sv *Supervisor) resendNote(ev *store.Event, c Command) (outcome, error) {
	r, err := store.GetNote(sv.S.DB, c.Note)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{}, reject("no note %d", c.Note)
	}
	if err != nil {
		return outcome{}, err
	}
	if r.State != store.NoteFailed && r.State != store.NoteUnknown {
		return outcome{}, reject("note %d is %s, only a failed or unknown note can be resent", r.ID, r.State)
	}
	ws, err := commandWorkspace(sv.S.DB, "", c)
	if err != nil {
		return outcome{}, err
	}
	p, err := store.GetPresence(sv.S.DB, ws)
	if err != nil {
		return outcome{}, err
	}
	if err := unknownWhileAway(&r, p); err != nil {
		return outcome{}, reject("%v", err)
	}
	if sv.notify == nil {
		return outcome{}, reject("the supervisor has no notify command (AK_NOTIFY_CMD), so nothing would send note %d", r.ID)
	}
	// dispatchNotes would expire the note unsent once its item closed, so
	// the resend is refused here, where the captain sees why.
	items, _, err := Attention(sv.S, sv.now(), sv.cfg.BusyStale)
	if err != nil {
		return outcome{}, err
	}
	if !slices.ContainsFunc(items, func(it AttentionItem) bool { return it.Key == r.Key }) {
		return outcome{}, reject("note %d's %s item closed, so it isn't news any more; nothing was queued", r.ID, r.Kind)
	}
	detail := fmt.Sprintf("note %d %s queued to send again", r.ID, r.Kind)
	return outcome{fmt.Sprintf("note %d queued to send again", r.ID), func(tx *sql.Tx) error {
		// ResendNote refuses a note that moved since the read above.
		if err := store.ResendNote(tx, r.ID, sv.now()); err != nil || r.LaneID == "" {
			return err
		}
		return sv.auditLane(tx, r.LaneID, 0, ev.ID, "note_resent", detail)
	}}, nil
}

// unknownWhileAway refuses to resend note r, whose outcome is unknown, while
// its workspace's presence p is away. The note may have reached the user,
// so only their word resends it, and no away mandate stands in for that.
func unknownWhileAway(r *store.OutboxRow, p store.Presence) error {
	if r.State != store.NoteUnknown || p.Mode != store.Away {
		return nil
	}
	return fmt.Errorf("nobody knows whether note %d reached the user, so only their word resends it, and away mode "+
		"is on; nothing was sent. When they are back and say it didn't arrive, set_mode present, then resend it", r.ID)
}
