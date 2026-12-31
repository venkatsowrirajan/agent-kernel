package memory

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// EnvCompact turns compaction off everywhere when set to off. A repo turns
// it off for its own notes with its no_memory_compact setting.
const EnvCompact = "AK_MEMORY_COMPACT"

// Proposal replaces notes of one scope with one shorter note that keeps
// every fact: several ids merge them, one id shortens it.
type Proposal struct {
	IDs  []int64
	Text string
}

// Change is a proposal the kernel applied: New replaced From, which are
// archived as replaced by it.
type Change struct {
	New  store.Memory
	From []store.Memory
}

// Undo says how to take the change back: forget the new note, then
// restore each original under a new id.
func (c Change) Undo() string {
	ids := make([]string, len(c.From))
	for i := range c.From {
		ids[i] = fmt.Sprintf("#%d", c.From[i].ID)
	}
	return fmt.Sprintf("forget #%d, restore %s", c.New.ID, strings.Join(ids, " "))
}

// compactedInto starts the archive reason of a note compaction replaced.
const compactedInto = "compacted into #"

// Rejection is a proposal a guard refused, and why.
type Rejection struct {
	IDs []int64
	Why string
}

// Pass is what one compaction did to a scope.
type Pass struct {
	Applied  []Change
	Rejected []Rejection
	// Before is the scope's size before the pass. Over is set when the
	// scope is still over its budget after it.
	Before int
	Over   *Overage
}

// CompactOn reports whether compaction may change the notes of scope k:
// on unless AK_MEMORY_COMPACT is off, or, for a repo's notes, a registered
// checkout of it sets no_memory_compact.
func CompactOn(q store.Q, k key) (bool, error) {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvCompact))); v == "off" || v == "0" || v == "false" {
		return false, nil
	}
	if k.scope != Repo {
		return true, nil
	}
	rs, err := store.ListRepos(q)
	if err != nil {
		return false, err
	}
	for i := range rs {
		r := &rs[i]
		if r.Origin == "" {
			continue
		}
		repo, err := store.MemoryRepo(q, OriginKey(r.Origin, r.Path))
		if err != nil {
			return false, err
		}
		if repo != k.repo {
			continue
		}
		// A checkout whose settings don't parse counts as off: when in
		// doubt, leave the notes for the user.
		if rc, err := devlane.ParseRepoConfig(r); err != nil || rc.NoMemoryCompact {
			return false, nil
		}
	}
	return true, nil
}

// policyWords marks the text of a note about a decision or a merge or
// review policy. It only backs up the real marker, a pinned tier: such a
// note should be pinned, and this catches one that isn't yet.
var policyWords = regexp.MustCompile(`(?i)\b(decision|decided|policy|policies|merge rule|review rule)`)

// Locked reports why compaction may not change m, or "" if it may. Only
// the user changes a pinned note, a note about a decision or a merge or
// review policy, or a worker's note they haven't reviewed.
func Locked(m *store.Memory) string {
	switch {
	case m.Status != Active:
		return fmt.Sprintf("#%d is %s, not a confirmed note", m.ID, m.Status)
	case m.Tier == Pinned:
		return fmt.Sprintf("#%d is pinned", m.ID)
	case policyWords.MatchString(m.Text):
		return fmt.Sprintf("#%d is about a decision or policy", m.ID)
	}
	return ""
}

// spanOrWord matches a code span or a word.
var spanOrWord = regexp.MustCompile("`[^`]+`|\\S+")

// facts are the exact things text names: code spans, numbers, paths, ids,
// flags and identifiers. A note that keeps every fact keeps each of them.
func facts(text string) []string {
	var out []string
	for _, w := range spanOrWord.FindAllString(text, -1) {
		if strings.HasPrefix(w, "`") {
			out = append(out, strings.Trim(w, "`"))
			continue
		}
		w = strings.TrimFunc(w, func(r rune) bool { return strings.ContainsRune(`,;:!?()[]{}"'“”‘’`, r) })
		w = strings.TrimRight(w, ".")
		if exact(w) {
			out = append(out, w)
		}
	}
	return out
}

// exact reports whether word w names something exact: it holds a digit or
// one of / _ # = @ ., is a flag like -timeout, is all capitals like TMPDIR,
// or mixes case past its first letter, like a Go name.
func exact(w string) bool {
	if strings.ContainsAny(w, "0123456789/_#=@.") {
		return true
	}
	if f := strings.TrimLeft(w, "-"); f != w && f != "" {
		return true
	}
	upper, lower, inner := 0, 0, false
	for i, r := range w {
		if unicode.IsUpper(r) {
			upper++
			inner = inner || i > 0
		}
		if unicode.IsLower(r) {
			lower++
		}
	}
	return upper >= 2 && lower == 0 || inner && lower > 0 && len(w) >= 4
}

// KeptWords is the share of each note's content words a compacted note must
// keep, so a merge never quietly turns into a forget.
const KeptWords = 0.6

// stopwords aren't content words.
var stopwords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`the and for are but not you all any can had has have her was one our out
		with that this from they will would there their what when which who how its into than then them
		these those some such only also just more most other over very each been being does did doing
		about after before because while where your yours should could must may might shall`) {
		stopwords[w] = true
	}
}

// contentWords are text's distinct lower-case words of three or more
// letters or digits, without stopwords.
func contentWords(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len([]rune(w)) >= 3 && !stopwords[w] {
			out[w] = true
		}
	}
	return out
}

// lostFact is a fact or too many content words of old that text drops, as a
// reason to refuse, or "" when text keeps them. A fact counts as kept only
// as a whole token of text, so 11 isn't kept by 110.
func lostFact(old *store.Memory, text string) string {
	kept := map[string]bool{}
	for _, f := range facts(text) {
		kept[f] = true
	}
	for _, f := range facts(old.Text) {
		if !kept[f] {
			return fmt.Sprintf("the new text drops %q, which #%d names", f, old.ID)
		}
	}
	words, now := contentWords(old.Text), contentWords(text)
	n := 0
	for w := range words {
		if now[w] {
			n++
		}
	}
	if len(words) > 0 && float64(n) < KeptWords*float64(len(words)) {
		return fmt.Sprintf("the new text keeps %d of #%d's %d content words, under %d%%", n, old.ID, len(words),
			int(KeptWords*100))
	}
	return ""
}

// Compact applies the proposals that pass every guard, each as its own
// change, and rejects the rest with why. All of them must be about one
// scope. The guards: compaction is on for the scope; no proposal forgets a
// note or names one twice; every note is a live confirmed note of the
// scope that isn't Locked; the notes share one tier and until; the new
// text passes CheckText, keeps every fact the notes name, matches no other
// note and is smaller than the notes it replaces.
func Compact(q store.Q, now int64, ps []Proposal) (Pass, error) {
	var pass Pass
	if len(ps) == 0 {
		return pass, refuse("propose at least one merge or shortening")
	}
	var k *key
	for _, p := range ps {
		for _, id := range p.IDs {
			m, err := store.GetMemory(q, id)
			if errors.Is(err, store.ErrNotFound) {
				continue // compactOne rejects it
			}
			if err != nil {
				return pass, err
			}
			if mk := keyOf(m); k == nil {
				k = &mk
			} else if mk != *k {
				return pass, refuse("#%d is in another scope; compact one scope at a time", m.ID)
			}
		}
	}
	if k == nil {
		return pass, refuse("none of the proposals names a note")
	}
	on, err := CompactOn(q, *k)
	if err != nil {
		return pass, err
	}
	if !on {
		return pass, refuse("compaction is off for %s; merges there wait for the user (revise_memory)", scopeName(k.scope, k.repo))
	}
	ms, err := store.ListMemory(q, k.filter(Active))
	if err != nil {
		return pass, err
	}
	pass.Before = Size(ms)
	used := map[int64]bool{}
	for _, p := range ps {
		c, why, err := compactOne(q, now, *k, p, used)
		if err != nil {
			return pass, err
		}
		if why != "" {
			pass.Rejected = append(pass.Rejected, Rejection{IDs: p.IDs, Why: why})
			continue
		}
		pass.Applied = append(pass.Applied, *c)
	}
	pass.Over, err = overage(q, now, *k)
	return pass, err
}

// compactOne applies p, or says why a guard refused it.
func compactOne(q store.Q, now int64, k key, p Proposal, used map[int64]bool) (*Change, string, error) {
	text := strings.TrimSpace(p.Text)
	switch {
	case len(p.IDs) == 0:
		return nil, "it names no note", nil
	case text == "":
		return nil, "an empty text would forget the notes; only the user forgets", nil
	}
	var olds []store.Memory
	for i, id := range p.IDs {
		if used[id] || slices.Contains(p.IDs[:i], id) {
			return nil, fmt.Sprintf("#%d is named twice in this pass", id), nil
		}
		m, err := store.GetMemory(q, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Sprintf("there is no note #%d", id), nil
		}
		if err != nil {
			return nil, "", err
		}
		if m.ID != id || m.Status == Archived {
			return nil, fmt.Sprintf("#%d is archived", id), nil
		}
		if keyOf(m) != k {
			return nil, fmt.Sprintf("#%d is in another scope", id), nil
		}
		if why := Locked(m); why != "" {
			return nil, why + "; only the user changes it", nil
		}
		if len(olds) > 0 && (m.Tier != olds[0].Tier || m.Until != olds[0].Until) {
			return nil, fmt.Sprintf("#%d and #%d differ in tier or until", olds[0].ID, m.ID), nil
		}
		olds = append(olds, *m)
	}
	text, err := CheckText(text)
	if IsRefused(err) {
		return nil, err.Error(), nil
	}
	if err != nil {
		return nil, "", err
	}
	for i := range olds {
		if why := lostFact(&olds[i], text); why != "" {
			return nil, why, nil
		}
	}
	// The user's, as a revise is: every note it replaces was confirmed.
	m := store.Memory{Scope: k.scope, Repo: k.repo, Text: text, Norm: Normalize(text), Tier: olds[0].Tier,
		Until: olds[0].Until, Status: Active, Source: FromUser, CreatedAt: now, WorkspaceID: k.ws}
	for _, o := range olds {
		// A merge isn't a confirmation, so the clocks keep the notes' latest.
		m.ReinforcedAt, m.ConfirmedAt = max(m.ReinforcedAt, o.ReinforcedAt), max(m.ConfirmedAt, o.ConfirmedAt)
		m.Reinforced += o.Reinforced
	}
	// A 10-digit id, as CheckSize assumes, so the new note's real id can't
	// make it bigger than measured.
	probe := m
	probe.ID = 1_000_000_000
	if n, was := Size([]store.Memory{probe}), Size(olds); n >= was {
		return nil, fmt.Sprintf("the new text is %d bytes, not smaller than the %d it replaces", n, was), nil
	}
	same, err := find(q, k, m.Norm, p.IDs)
	if err != nil {
		return nil, "", err
	}
	if same != nil {
		return nil, fmt.Sprintf("that text is already note #%d", same.ID), nil
	}
	if err := store.InsertMemory(q, &m); err != nil {
		return nil, "", err
	}
	c := &Change{New: m}
	for i := range olds {
		used[olds[i].ID] = true
		if err := archive(q, now, &olds[i], fmt.Sprintf("%s%d", compactedInto, m.ID), m.ID); err != nil {
			return nil, "", err
		}
		c.From = append(c.From, olds[i])
	}
	return c, "", nil
}
