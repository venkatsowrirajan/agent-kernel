package memory

import (
	"errors"
	"strings"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Kinds of memory_matches record.
const (
	// Corroboration: a lane saved a live note's text without the note in its
	// brief, so it found the fact on its own. The kernel saw it, unlike
	// memory_used, which is the worker's claim.
	Corroboration = "corroboration"
	// RecallMiss: a worker saved the text of an archived note.
	RecallMiss = "recall_miss"
	// ShadowMatch: what the shadow matcher would have matched. It acts on
	// nothing.
	ShadowMatch = "shadow"
)

// ExactMatcher names matches on Normalize's form, the only matcher that acts.
const ExactMatcher = "exact"

// Outcomes: what the kernel did on a match.
const (
	OutcomeKept     = "kept"     // no new note: the live one stands for it
	OutcomeRestored = "restored" // the archived note saved again, as saved_id
	OutcomeRefused  = "refused"  // the user dropped it, so the save was refused
	OutcomeReplaced = "replaced" // the archived note was replaced by another, so the save is a new note
	OutcomeNone     = "none"     // a shadow record
)

// corroborate logs a worker's restatement of live note same as
// corroboration, when it is independent: another lane's, and not shown in
// the saving run's brief. It changes nothing about the note.
func corroborate(q store.Q, now int64, n Note, same *store.Memory, res *Result) error {
	if n.LaneID == "" || same.LaneID == n.LaneID || has(n.Shown, same.ID) {
		return nil
	}
	return logMatch(q, res, store.MemoryMatch{At: now, Kind: Corroboration, Matcher: ExactMatcher, Score: 1,
		NoteID: same.ID, SavedID: same.ID, Outcome: OutcomeKept, LaneID: n.LaneID, RunID: n.RunID})
}

// recall restores archived note gone, whose text a worker saved again, and
// logs the recall miss.
func recall(q store.Q, now int64, n Note, gone *store.Memory) (Result, error) {
	res, err := restore(q, now, gone, &n)
	if err != nil {
		return res, err
	}
	err = logMatch(q, &res, store.MemoryMatch{At: now, Kind: RecallMiss, Matcher: ExactMatcher, Score: 1,
		NoteID: gone.ID, SavedID: res.Note.ID, Outcome: OutcomeRestored, LaneID: n.LaneID, RunID: n.RunID})
	return res, err
}

// afterNew logs what a worker's new note m matched: an archived note
// replaced by another, which isn't restored (its replacement may say it was
// wrong), and the shadow matcher's best match.
func afterNew(q store.Q, now int64, n Note, m *store.Memory, res *Result) error {
	k := keyOf(m)
	gone, err := lastArchived(q, k, m.Norm)
	if err != nil {
		return err
	}
	if gone != nil && gone.ReplacedBy != 0 {
		if err := logMatch(q, res, store.MemoryMatch{At: now, Kind: RecallMiss, Matcher: ExactMatcher, Score: 1,
			NoteID: gone.ID, SavedID: m.ID, Outcome: OutcomeReplaced, LaneID: n.LaneID, RunID: n.RunID}); err != nil {
			return err
		}
	}
	all, err := store.ListMemory(q, k.filter())
	if err != nil {
		return err
	}
	var best *store.Memory
	bestScore := 0.0
	for i := range all {
		o := &all[i]
		if o.ID == m.ID || o.Norm == m.Norm {
			continue // exact matches are the exact matcher's
		}
		if s := Shadow.Score(m.Text, o.Text); s > bestScore {
			best, bestScore = o, s
		}
	}
	if best == nil || bestScore < ShadowFloor {
		return nil
	}
	return logMatch(q, res, store.MemoryMatch{At: now, Kind: ShadowMatch, Matcher: Shadow.Name(), Score: bestScore,
		NoteID: best.ID, SavedID: m.ID, Outcome: OutcomeNone, LaneID: n.LaneID, RunID: n.RunID})
}

// LogRefused logs a recall miss when err is a refusal of worker note n
// because the user dropped its text: the note stays refused, but the digest
// can show that a worker found it again.
func LogRefused(q store.Q, now int64, n Note, err error) error {
	var r *Refused
	if !errors.As(err, &r) || r.dropped == 0 || n.LaneID == "" {
		return nil
	}
	return logMatch(q, nil, store.MemoryMatch{At: now, Kind: RecallMiss, Matcher: ExactMatcher, Score: 1,
		NoteID: r.dropped, Outcome: OutcomeRefused, LaneID: n.LaneID, RunID: n.RunID})
}

// logMatch records m once per lane, and adds it to res when res isn't nil.
func logMatch(q store.Q, res *Result, m store.MemoryMatch) error {
	ok, err := store.InsertMemoryMatch(q, &m)
	if err != nil || !ok {
		return err
	}
	if res != nil {
		res.Matches = append(res.Matches, m)
	}
	return nil
}

// Matcher scores how alike two notes' texts are, from 0 to 1.
type Matcher interface {
	Name() string
	Score(a, b string) float64
}

// Shadow is the matcher that runs in shadow: what it would match is logged,
// with its score, and nothing else changes. Whether it ever acts is the
// user's call, made on its measured precision.
var Shadow Matcher = Overlap{}

// ShadowFloor is the lowest score a shadow record keeps. It is set low so
// precision can be measured at any cutoff above it.
const ShadowFloor = 0.4

// Overlap is the Dice coefficient of two texts' distinctive words: words of
// three or more characters that aren't common English. It reads text only.
type Overlap struct{}

func (Overlap) Name() string { return "overlap-v1" }

func (Overlap) Score(a, b string) float64 {
	ta, tb := words(a), words(b)
	if len(ta) == 0 || len(tb) == 0 {
		return 0
	}
	both := 0
	for w := range ta {
		if tb[w] {
			both++
		}
	}
	return 2 * float64(both) / float64(len(ta)+len(tb))
}

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_./-", r)
	}) {
		w = strings.Trim(w, "./-")
		if len(w) >= 3 && !common[w] {
			out[w] = true
		}
	}
	return out
}

var common = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for are but not you all any can has had its was one our out use with
		that this from they then than them when what which will into only also each does dont before after have
		been there their would should could about every other some more most just like over under because while
		where here note notes it's don't isn't doesn't`) {
		common[w] = true
	}
}
