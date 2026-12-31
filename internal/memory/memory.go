// Package memory is what agent-kernel keeps between tasks: notes for the user,
// which apply to every repo, notes for each workspace other than default, and
// notes for each repo. Every worker's brief carries the user's notes, its
// lane's workspace's notes and its repo's notes, and the captain's assistant
// reads the user's. The rules here are deterministic. Judging what is worth
// keeping and merging near-duplicates is left to models: workers propose
// notes, and the user's assistant curates them through the memory skill.
package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Scopes.
const (
	User      = "user"
	Workspace = "workspace"
	Repo      = "repo"
)

// key names the notes of one scope: a repo's by its key, a workspace's by
// its id. User and repo notes have workspace 0.
type key struct {
	scope, repo string
	ws          int64
}

func keyOf(m *store.Memory) key { return key{m.Scope, m.Repo, m.WorkspaceID} }

func (k key) filter(statuses ...string) store.MemoryFilter {
	return store.MemoryFilter{Scope: k.scope, Repo: k.repo, WorkspaceID: k.ws, Statuses: statuses}
}

// Tiers: a pinned note is never archived but comes up for review; an aging
// one is archived when nothing confirms or uses it for AgingLaneDays; a
// perishable one names when it stops holding and is archived after
// PerishableDays. clock.go has the clocks.
const (
	Pinned     = "pinned"
	Aging      = "aging"
	Perishable = "perishable"
)

// Statuses. An unreviewed note is a worker's or a stow's, not yet confirmed
// by the user. A moving note is a confirmed test note waiting for a docs lane
// to move it into its repo's docs (moves.go). It stays out of briefs and the
// repo's budget.
const (
	Active     = "active"
	Unreviewed = "unreviewed"
	Moving     = "moving"
	Archived   = "archived"
)

// Sources. A stow note is one an auto-stow pulled from a captain session's
// transcript before compaction.
const (
	FromUser   = "user"
	FromWorker = "worker"
	FromStow   = "stow"
)

// proposed says whether a note from source waits for the user's word.
func proposed(source string) bool { return source == FromWorker || source == FromStow }

// MaxText and MaxUntil are bytes of a note's text and until. Budgets
// (Budgets) are bytes of the notes' lines in a brief (Size).
const (
	MaxText  = 1000
	MaxUntil = 200
)

var live = []string{Active, Unreviewed, Moving}

// Refused is a request the rules turn down; its text says what to do instead.
// dropped is the note the user dropped, when that is why.
type Refused struct {
	msg     string
	dropped int64
}

func (e *Refused) Error() string { return e.msg }

func refuse(format string, args ...any) error { return &Refused{msg: fmt.Sprintf(format, args...)} }

// IsRefused reports whether err is a refusal rather than a failure.
func IsRefused(err error) bool {
	var r *Refused
	return errors.As(err, &r)
}

// Size is the most bytes ms can take in a brief, the measure budgets use. It
// counts each note's longest tags, so it doesn't grow as notes age.
func Size(ms []store.Memory) int {
	n := 0
	for i := range ms {
		n += len(widest(&ms[i]))
	}
	return n
}

// CheckSize refuses a note Add would refuse for its size, before it has an
// id, given the budget it counts against. It assumes a 10-digit id, so a
// note it passes never fails for size. n.Text is as CheckText returns it.
func CheckSize(n Note, budget int) error {
	tier, err := tierOf(n.Scope, n.Tier, n.Until, n.Source)
	if err != nil {
		return err
	}
	status := Active
	if proposed(n.Source) {
		status = Unreviewed
	}
	return sizeFits(&store.Memory{ID: 9_999_999_999, Scope: n.Scope, Repo: n.Repo, Text: n.Text, Tier: tier, Until: n.Until,
		Status: status, LaneID: n.LaneID, Corrects: n.Corrects, WorkspaceID: n.WorkspaceID}, budget)
}

// checkSize refuses a note that would fill its budget alone, which blank
// lines can do: each one is indented in a brief.
func checkSize(q store.Q, m *store.Memory) error {
	budget, err := budgetOf(q, keyOf(m), m.Status)
	if err != nil {
		return err
	}
	return sizeFits(m, budget)
}

func sizeFits(m *store.Memory, budget int) error {
	if n := Size([]store.Memory{*m}); n > budget {
		return refuse("this note takes %d bytes in a brief, over the %d-byte budget of %s. Shorten it.",
			n, budget, scopeName(m.Scope, m.Repo))
	}
	return nil
}

// Normalize is the form two notes must share to count as the same note.
func Normalize(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	s = strings.Map(func(r rune) rune {
		if r == '`' || r == '"' || r == '\'' {
			return -1
		}
		return r
	}, s)
	return strings.TrimRight(s, ".!;: ")
}

// The secret check is best-effort: it knows common token formats, not every
// secret. There is no entropy check, since commit SHAs and hashes are normal
// in repo notes.
var (
	// These prefixes are distinctive enough to match glued to a word.
	secret = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|A(?:KIA|SIA|BIA|CCA)[A-Z2-7]{16}|glpat-[A-Za-z0-9_-]{20,}|` +
		`\b(xox[abprs]-[A-Za-z0-9-]{10,}|npm_[A-Za-z0-9]{36}|pypi-[A-Za-z0-9_-]{50,}|` +
		`AIza[0-9A-Za-z_-]{35}|[rs]k_(?:live|test)_[A-Za-z0-9]{20,}|AGE-(?:SECRET-KEY-(?:PQ-)?|PLUGIN-PQ-)1[02-9AC-HJ-NP-Z]{58}|` + // age: bech32, PQ- and PLUGIN-PQ- since age 1.3
		`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})|` +
		// PEM, RFC 4716 (SSH2, four dashes) and PGP 2.x (SECRET) headers, and PuTTY's .ppk.
		`-{4,5} ?BEGIN [A-Z0-9 ]*(?:PRIVATE|SECRET) KEY[A-Z ]*-{4,5}|PuTTY-User-Key-File-[0-9]+:|` +
		`hooks\.slack\.com/(?:services|workflows|triggers)/[A-Za-z0-9_/-]{20,}|` +
		`discord(?:app)?\.com/api/(?:v[0-9]+/)?webhooks/[0-9]+/[A-Za-z0-9_-]{20,}|` +
		// A password in a URL. One that starts with $, <, {, [ or a printf
		// verb, or is all asterisks, is a variable, placeholder or redaction.
		// %XX is a percent-escape, so a real password. Userinfo ends at ? or #.
		`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#:@]*:(?:[^\s/?#@$<{*%\[]|%[0-9A-Fa-f]{2}|\*+[^\s/?#@*])[^\s/?#@]*@|` +
		`(?i:aws_secret_access_key|SecretAccessKey)["']?\s*[:=]\s*["']?[A-Za-z0-9/+]{40}`)
	// An sk- key or a bearer token has digits; a kebab-case name or prose
	// after "sk-" or "Bearer" usually has none.
	withDigits = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}|(?i:\bbearer)\s+[A-Za-z0-9._~+/-]{20,}`)
)

// HasSecret reports whether s looks like it holds a token or private key.
func HasSecret(s string) bool {
	// Stored notes may predate unseen, and Expired checks them as stored.
	s = unseen(s)
	if secret.MatchString(s) {
		return true
	}
	for _, k := range withDigits.FindAllString(s, -1) {
		if strings.ContainsAny(k, "0123456789") {
			return true
		}
	}
	return false
}

// lineBreaks are the other ways to break a line. Quoting marks each line
// after a "\n", so they become one.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n",
	"\u2028", "\n", "\u2029", "\n")

// Newlines turns every line break in s into "\n".
func Newlines(s string) string { return lineBreaks.Replace(s) }

// unseen drops characters that don't show: format characters (zero-width,
// bidi controls, soft hyphen, BOM), variation selectors, and the other
// default-ignorable ones (the combining grapheme joiner, Hangul fillers).
// They reorder or hide text in a terminal, and one inside a token hides it
// from the secret check.
func unseen(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, s)
}

// CheckText trims a note, makes every line break a newline, drops other
// control characters but tab (notes reach terminals) and format characters,
// and refuses an empty, oversized or secret-bearing one. Notes go into every
// later brief, so a secret in one would spread.
func CheckText(s string) (string, error) {
	s = cleanText(s)
	switch {
	case s == "":
		return "", refuse("the note is empty")
	case len(s) > MaxText:
		return "", refuse("the note is %d bytes; keep one note under %d bytes: one fact, stated briefly", len(s), MaxText)
	case HasSecret(s):
		return "", refuse("the note looks like it holds a secret (a token or private key), and notes go into every " +
			"later brief; name where the secret lives instead, such as an environment variable")
	}
	return s, nil
}

func cleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, unseen(lineBreaks.Replace(s))))
}

func cleanUntil(s string) string {
	return strings.Join(strings.FieldsFunc(unseen(s), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// Clean gives m's text and until as CheckText and CheckUntil would leave
// them, so a note saved before a check existed reads and matches as a new
// one would. It reports whether m changed.
func Clean(m *store.Memory) bool {
	text, until := cleanText(m.Text), cleanUntil(m.Until)
	if text == m.Text && until == m.Until {
		return false
	}
	m.Text, m.Until, m.Norm = text, until, Normalize(text)
	return true
}

// CheckUntil puts an until on one line (it is printed as a tag), drops
// format characters, and refuses a long or secret-bearing one.
func CheckUntil(s string) (string, error) {
	s = cleanUntil(s)
	switch {
	case len(s) > MaxUntil:
		return "", refuse("until is %d bytes; say when the note stops holding in under %d", len(s), MaxUntil)
	case HasSecret(s):
		return "", refuse("until looks like it holds a secret (a token or private key); say when the note stops holding")
	}
	return s, nil
}

// OriginKey names a repo by its origin URL without scheme, credentials, port
// or .git, so every clone and worktree of one repo shares its notes:
// git@github.com:o/r.git and https://github.com/o/r both give github.com/o/r.
// A local origin is an absolute path; a relative one resolves against top.
func OriginKey(raw, top string) string {
	return store.MemoryOriginKey(raw, top)
}

// LaneKey is the key of a lane's repo, resolving verified renames since submit.
func LaneKey(q store.Q, l *store.Lane) (string, error) {
	if l.ID != "" {
		var key string
		err := q.QueryRow(`SELECT repo FROM memory_lane_repos WHERE lane_id = ?`, l.ID).Scan(&key)
		if err == nil || !errors.Is(err, sql.ErrNoRows) {
			return key, err
		}
	}
	if l.OriginURL != "" {
		return store.MemoryRepo(q, OriginKey(l.OriginURL, l.Repo))
	}
	key, err := RepoKey(l.Repo)
	if err != nil {
		return "", err
	}
	return store.MemoryRepo(q, key)
}

// RepoKey is the key of the repo checked out at dir.
func RepoKey(dir string) (string, error) {
	top, u, err := devlane.Origin(dir)
	if err != nil {
		return "", err
	}
	return OriginKey(u, top), nil
}

// Note is a note to add.
type Note struct {
	Scope string // User, Workspace or Repo
	Repo  string // the repo key, for Repo
	// WorkspaceID is the workspace, for Workspace. default (0) has no
	// workspace notes: a note for all work is a user note.
	WorkspaceID int64
	Text        string
	// Tier defaults to Perishable when Until is set, else Pinned for a user
	// note and Aging for a workspace or repo note.
	Tier   string
	Until  string
	Source string // FromUser, FromWorker or FromStow
	// LaneID is the worker's lane, or a stow's lane. A stow note needs it.
	LaneID string
	// CaptainSession is the captain_sessions row a stow note came from. A
	// stow note needs it.
	CaptainSession int64
	// Corrects names a note a worker found wrong. Confirming this note
	// archives that one.
	Corrects int64
	// RunID and Shown are a worker's run and the notes its brief showed, for
	// the match log: restating a note it was shown isn't independent.
	RunID int64
	Shown []int64
	// Category is a worker's "" or Tests. Other sources' is dropped.
	Category string
}

// Result is what a change did.
type Result struct {
	Note store.Memory
	// Existing: the text was already a note, which stands for it.
	Existing bool
	// Archived lists notes the change replaced: the note a confirmed
	// correction names, or the notes a revision merged.
	Archived []store.Memory
	// Dropped lists a repo's unreviewed notes archived, least recently
	// reinforced first, to keep them within their own budget.
	Dropped []store.Memory
	// Over is the note's scope when its confirmed notes are over their budget
	// after the change. Nothing confirmed is archived for that: the captain
	// gets an attention item to propose merges.
	Over *Overage
	// Matches are what a worker's note matched, as logged in memory_matches.
	Matches []store.MemoryMatch
}

func tierOf(scope, tier, until, source string) (string, error) {
	if tier == "" {
		switch {
		case until != "":
			tier = Perishable
		case scope == User && !proposed(source):
			tier = Pinned
		default:
			tier = Aging
		}
	}
	switch tier {
	case Pinned, Aging, Perishable:
	default:
		return "", refuse("tier must be pinned, aging or perishable, not %q", tier)
	}
	if tier == Perishable && until == "" {
		return "", refuse("a perishable note needs until: when it stops holding, such as a PR landing")
	}
	if tier != Perishable && until != "" {
		return "", refuse("until applies only to a perishable note")
	}
	if tier == Pinned && proposed(source) {
		return "", refuse("only the user pins notes")
	}
	return tier, nil
}

func scopeName(scope, repo string) string {
	switch scope {
	case User:
		return "user memory"
	case Workspace:
		return "the workspace's memory"
	}
	return "memory for " + repo
}

// Add records a note. A user's note is active at once; a worker's is
// unreviewed, and only a workspace or repo note. A stow's is unreviewed, in
// any scope, and names its stow lane and captain session. One stow saves at
// most store.MaxStowItems notes and todos, and a stow note never drops a
// worker's note for a budget. A note whose text matches one already live in
// its scope stands for that one instead, and a stow's restating it changes
// nothing. A worker can't save the
// text of a note the user forgot or rejected. The user restating a note
// reinforces it, confirms it if it is a worker's, and applies any tier or
// until they give. A worker restating one leaves it as it was, unless its
// time is up: then it is archived and the worker's note is new. A worker's
// note may drop older unreviewed ones to keep them within their budget; a
// note the user wrote or confirmed is kept over budget, and Result.Over says
// so.
func Add(q store.Q, now int64, n Note) (Result, error) {
	var res Result
	text, err := CheckText(n.Text)
	if err != nil {
		return res, err
	}
	if n.Until, err = CheckUntil(n.Until); err != nil {
		return res, err
	}
	switch n.Scope {
	case User:
		if n.Source == FromWorker {
			return res, refuse("a worker writes repo or workspace notes only")
		}
		n.Repo, n.WorkspaceID = "", 0
	case Workspace:
		if err := checkWorkspace(q, n.WorkspaceID); err != nil {
			return res, err
		}
		n.Repo = ""
	case Repo:
		if n.Repo == "" {
			return res, refuse("a repo note needs its repo")
		}
		if n.Repo, err = store.MemoryRepo(q, n.Repo); err != nil {
			return res, err
		}
		n.WorkspaceID = 0
	default:
		return res, refuse("scope must be user, workspace or repo, not %q", n.Scope)
	}
	k := key{n.Scope, n.Repo, n.WorkspaceID}
	switch n.Source {
	case FromWorker:
	case FromStow:
		if n.LaneID == "" || n.CaptainSession == 0 {
			return res, refuse("a stow note needs its stow lane and captain session")
		}
		n.Corrects = 0
	default:
		n.Source, n.Corrects = FromUser, 0
	}
	if n.Source != FromStow {
		n.CaptainSession = 0
	}
	if n.Source != FromWorker {
		n.Category = ""
	} else if n.Category, err = CheckCategory(n.Category); err != nil {
		return res, err
	}
	tier, err := tierOf(n.Scope, n.Tier, n.Until, n.Source)
	if err != nil {
		return res, err
	}
	if n.Corrects != 0 {
		// A worker may name a note archived since its brief was written; the
		// correction still stands as a note of its own.
		if old, err := store.GetMemory(q, n.Corrects); err != nil || old.Status == Archived ||
			keyOf(old) != k || Protected(old) {
			n.Corrects = 0
		} else {
			n.Corrects = old.ID
		}
	}
	norm := Normalize(text)
	same, err := find(q, k, norm, nil)
	if err != nil {
		return res, err
	}
	expiredNow := false
	if same != nil && proposed(n.Source) {
		// Archive a note whose time is up, as the next Curate would, so a
		// worker's restatement doesn't depend on when something last curated.
		reason, err := Expired(q, same, now)
		if err != nil {
			return res, err
		}
		if reason != "" {
			if err := archive(q, now, same, reason, 0); err != nil {
				return res, err
			}
			same, expiredNow = nil, true
		}
	}
	if same == nil && proposed(n.Source) {
		if err := dropped(q, k, norm); err != nil {
			return res, err
		}
	}
	if same != nil && n.Source == FromStow {
		return Result{Note: *same, Existing: true}, nil
	}
	if same != nil && n.Source == FromWorker {
		// A worker restating a note is not the user's word, so its clock stays.
		res = Result{Note: *same, Existing: true}
		err := corroborate(q, now, n, same, &res)
		return res, err
	}
	if n.Source == FromStow {
		if items, err := store.StowItems(q, n.LaneID); err != nil {
			return res, err
		} else if items >= store.MaxStowItems {
			return res, refuse("stow lane %s already saved %d items, the most one stow saves", n.LaneID, items)
		}
	}
	if same == nil && n.Source == FromWorker && !expiredNow {
		gone, err := lastArchived(q, k, norm)
		if err != nil {
			return res, err
		}
		if gone != nil && gone.ReplacedBy == 0 {
			return recall(q, now, n, gone)
		}
	}
	if same != nil {
		res.Existing = true
		same.ReinforcedAt = now
		same.Reinforced++
		if n.Tier != "" || n.Until != "" {
			same.Tier, same.Until = tier, n.Until
		} else {
			pinKept(same)
		}
		moving := same.Status == Moving
		if same.Status == Unreviewed {
			if res.Archived, err = activate(q, now, same); err != nil {
				return res, err
			}
		}
		if !moving {
			same.ConfirmedAt = now
		}
		if err := store.SaveMemory(q, same); err != nil {
			return res, err
		}
		res.Note = *same
		res.Dropped, res.Over, err = fit(q, now, k, []int64{same.ID})
		return res, err
	}
	status := Active
	if proposed(n.Source) {
		status = Unreviewed
	}
	m := store.Memory{Scope: n.Scope, Repo: n.Repo, Text: text, Norm: norm, Tier: tier, Until: n.Until, Status: status,
		Source: n.Source, LaneID: n.LaneID, Corrects: n.Corrects, CreatedAt: now, ReinforcedAt: now, WorkspaceID: n.WorkspaceID,
		CaptainSession: n.CaptainSession, Category: n.Category}
	if err := store.InsertMemory(q, &m); err != nil {
		return res, err
	}
	if err := checkSize(q, &m); err != nil {
		return res, err
	}
	res.Note = m
	if n.Source == FromWorker {
		if err := afterNew(q, now, n, &m, &res); err != nil {
			return res, err
		}
	}
	res.Dropped, res.Over, err = fitFor(q, now, k, []int64{m.ID}, n.Source == FromStow)
	return res, err
}

// checkWorkspace refuses a workspace note for default or for a workspace
// that isn't active.
func checkWorkspace(q store.Q, id int64) error {
	if id == 0 {
		return refuse("the default workspace has no workspace notes: a note for all work is a user note, and one " +
			"about a repo is a repo note")
	}
	w, err := store.GetWorkspace(q, id)
	if errors.Is(err, store.ErrNotFound) {
		return refuse("there is no workspace #%d", id)
	}
	if err != nil {
		return err
	}
	if w.Status != "active" {
		return refuse("workspace %s is %s, so it takes no new notes", w.Name, w.Status)
	}
	return nil
}

// find returns the live note in a scope with this normalized text, skipping
// the ids in skip.
func find(q store.Q, k key, norm string, skip []int64) (*store.Memory, error) {
	ms, err := store.ListMemory(q, k.filter(live...))
	if err != nil {
		return nil, err
	}
	for i := range ms {
		if ms[i].Norm == norm && !has(skip, ms[i].ID) {
			return &ms[i], nil
		}
	}
	return nil, nil
}

// Dropped refuses a worker's note whose text the user dropped from its
// scope (n's Scope, Repo and WorkspaceID), unless a live note says the same.
func Dropped(q store.Q, n Note) error {
	k := key{n.Scope, n.Repo, n.WorkspaceID}
	norm := Normalize(n.Text)
	if same, err := find(q, k, norm, nil); err != nil || same != nil {
		return err
	}
	return dropped(q, k, norm)
}

// dropped refuses a worker's note the user forgot or rejected. Only the
// user's word brings one back; a note that aged out may be proposed again.
func dropped(q store.Q, k key, norm string) error {
	gone, err := lastArchived(q, k, norm)
	if err != nil || gone == nil || !droppedByUser(gone) {
		return err
	}
	return &Refused{fmt.Sprintf("the user dropped this note as #%d (%s); don't save it again. If you found it "+
		"holds, say so in your report.", gone.ID, gone.ArchiveReason), gone.ID}
}

// lastArchived returns the most recently archived note in a scope with
// this normalized text.
func lastArchived(q store.Q, k key, norm string) (*store.Memory, error) {
	ms, err := store.ListMemory(q, k.filter(Archived))
	if err != nil {
		return nil, err
	}
	var last *store.Memory
	for i := range ms {
		if ms[i].Norm == norm && (last == nil || ms[i].ArchivedAt >= last.ArchivedAt) {
			last = &ms[i]
		}
	}
	return last, nil
}

// Who forgets a note: the user, or the captain acting on its own, as a
// stow sweep does. Only the user's forget keeps a worker from saving the
// note again.
const (
	ByUser    = "user"
	ByCaptain = "captain"
)

// Forget's reason is one of these and then who: an unreviewed note is
// rejected, any other forgotten.
const (
	forgotten = "forgotten by the "
	rejected  = "rejected by the "
)

// byKernel starts the reason of every note the kernel archives on its own.
const byKernel = "by the kernel: "

func droppedByUser(m *store.Memory) bool {
	return strings.HasPrefix(m.ArchiveReason, forgotten+ByUser) || strings.HasPrefix(m.ArchiveReason, rejected+ByUser)
}

func has(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func archive(q store.Q, now int64, m *store.Memory, reason string, by int64) error {
	m.Status, m.ArchivedAt, m.ArchiveReason, m.ReplacedBy = Archived, now, reason, by
	return store.SaveMemory(q, m)
}

// fit keeps a repo's or workspace's unreviewed notes within their budget, archiving the
// least recently reinforced first, never one in keep, and measures the
// scope's confirmed notes against theirs. Confirmed notes are never archived
// for a budget: over it, they stay and the Overage says by how much. It
// refuses when unreviewed notes in keep alone are over their budget, so the
// caller's transaction rolls back.
func fit(q store.Q, now int64, k key, keep []int64) ([]store.Memory, *Overage, error) {
	return fitFor(q, now, k, keep, false)
}

// fitFor is fit, archiving only stow notes for the budget when stowOnly is
// set: a stow's note never drops a worker's.
func fitFor(q store.Q, now int64, k key, keep []int64, stowOnly bool) ([]store.Memory, *Overage, error) {
	budget, err := budgetOf(q, k, Unreviewed)
	if err != nil {
		return nil, nil, err
	}
	dropped, left, kept, err := trim(q, now, k, budget, keep, stowOnly)
	if err != nil {
		return nil, nil, err
	}
	if left > 0 && len(kept) > 0 {
		name := k.repo
		switch k.scope {
		case Workspace:
			name = "this workspace"
		case User:
			name = "the user"
		}
		return nil, nil, refuse("the unreviewed notes for %s would be %d bytes over their %d-byte budget. Confirm or "+
			"forget some first.", name, left, budget)
	}
	over, err := overage(q, now, k)
	return dropped, over, err
}

// trim archives a scope's unreviewed notes, least recently reinforced first
// and never one in keep or pinned, and only stow notes when stowOnly is set,
// until they fit budget, and returns them, how many bytes remain over, and
// the notes in keep that are unreviewed.
func trim(q store.Q, now int64, k key, budget int, keep []int64, stowOnly bool) ([]store.Memory, int, []store.Memory, error) {
	ms, err := store.ListMemory(q, k.filter(Unreviewed))
	if err != nil {
		return nil, 0, nil, err
	}
	var kept []store.Memory
	for _, m := range ms {
		if has(keep, m.ID) {
			kept = append(kept, m)
		}
	}
	over := Size(ms) - budget
	if over <= 0 {
		return nil, 0, kept, nil
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].ReinforcedAt < ms[j].ReinforcedAt })
	var out []store.Memory
	for i := range ms {
		m := &ms[i]
		if over <= 0 {
			break
		}
		// A pinned unreviewed note is only reachable by hand; the user pinned it.
		if m.Tier == Pinned || has(keep, m.ID) || stowOnly && m.Source != FromStow {
			continue
		}
		size := Size(ms[i : i+1])
		if err := archive(q, now, m, overBudget, 0); err != nil {
			return nil, 0, nil, err
		}
		over -= size
		out = append(out, *m)
	}
	return out, max(over, 0), kept, nil
}

// overBudget is why trim archives an unreviewed note.
const overBudget = byKernel + "unreviewed notes over their budget: least recently reinforced"

// Curate cleans notes saved before a text check existed, archives notes that
// aged out, then keeps every scope's unreviewed notes within their budget.
// Notes in a workspace that isn't active don't age. It is idempotent and
// cheap, so it runs before every read that matters.
// Confirmed notes over a budget are left for the user: Overages lists them.
func Curate(q store.Q, now int64) ([]store.Memory, error) {
	ms, err := store.ListMemory(q, store.MemoryFilter{})
	if err != nil {
		return nil, err
	}
	asleep, err := inactiveWorkspaces(q)
	if err != nil {
		return nil, err
	}
	clock, err := NewClock(q, now, ms)
	if err != nil {
		return nil, err
	}
	var out []store.Memory
	keys := map[key]bool{}
	for i := range ms {
		m := &ms[i]
		// Archived notes too, since list_memory shows them and a dropped
		// one is matched by its norm.
		if Clean(m) {
			if err := store.CleanMemory(q, m); err != nil {
				return nil, err
			}
		}
		if !slices.Contains(live, m.Status) || asleep[m.WorkspaceID] {
			continue
		}
		if m.Scope != User || m.Status == Unreviewed {
			keys[keyOf(m)] = true
		}
		if reason := clock.Expired(m); reason != "" {
			if err := archive(q, now, m, reason, 0); err != nil {
				return nil, err
			}
			out = append(out, *m)
		}
	}
	for _, k := range sortedKeys(keys) {
		budget, err := budgetOf(q, k, Unreviewed)
		if err != nil {
			return nil, err
		}
		arch, _, _, err := trim(q, now, k, budget, nil, false)
		if err != nil {
			return nil, err
		}
		out = append(out, arch...)
	}
	return out, nil
}

// inactiveWorkspaces is the ids of workspaces that aren't active.
func inactiveWorkspaces(q store.Q) (map[int64]bool, error) {
	ws, err := store.ListWorkspaces(q)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, w := range ws {
		if w.Status != "active" {
			out[w.ID] = true
		}
	}
	return out, nil
}

// sortedKeys orders scope keys: the user's, then workspaces by id, then
// repos by key.
func sortedKeys(set map[key]bool) []key {
	keys := make([]key, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.scope != b.scope {
			return a.scope == User || a.scope == Workspace && b.scope == Repo
		}
		if a.ws != b.ws {
			return a.ws < b.ws
		}
		return a.repo < b.repo
	})
	return keys
}

// Reinforce records that a worker on repo, in workspace ws, relied on these
// notes and they held. Ids that are unreviewed, archived, expired, unknown,
// or about another repo or workspace are skipped: memory_used is worker
// input, so a worker can't keep another workspace's notes alive. Only the
// user's word keeps an unreviewed note past
// UnreviewedLaneDays, and an expired note is archived as soon as anything
// curates, so whether it came back would depend on when a lane last
// launched. It returns those it reinforced.
func Reinforce(q store.Q, now int64, ids []int64, repo string, ws int64) ([]int64, error) {
	var done []int64
	var reinforced []int64
	for _, id := range ids {
		if has(done, id) {
			continue
		}
		m, err := store.GetMemory(q, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if m.Status != Active || m.Scope == Repo && m.Repo != repo || m.Scope == Workspace && m.WorkspaceID != ws {
			continue
		}
		if why, err := Expired(q, m, now); err != nil || why != "" {
			if err != nil {
				return nil, err
			}
			continue
		}
		if !has(reinforced, m.ID) {
			m.ReinforcedAt = now
			m.Reinforced++
			if err := store.SaveMemory(q, m); err != nil {
				return nil, err
			}
			reinforced = append(reinforced, m.ID)
		}
		done = append(done, id)
	}
	return done, nil
}

func getLive(q store.Q, id int64) (*store.Memory, error) {
	m, err := store.GetMemory(q, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, refuse("there is no note #%d", id)
	}
	if err != nil {
		return nil, err
	}
	if m.Status == Archived {
		return nil, refuse("note #%d is archived (%s); restore_memory (ak memory restore %d) saves it again as a new note", id, m.ArchiveReason, id)
	}
	return m, nil
}

// Confirm records the user's word that notes hold: an unreviewed note
// becomes active (and archives a note it corrects), and any note counts as
// reinforced. A tier, if given, applies to each.
func Confirm(q store.Q, now int64, ids []int64, tier string) ([]Result, error) {
	if len(ids) == 0 {
		return nil, refuse("name the notes to confirm by id")
	}
	var err error
	if ids, err = canonicalIDs(q, ids); err != nil {
		return nil, err
	}
	for _, id := range ids {
		m, err := getLive(q, id)
		if err != nil {
			return nil, err
		}
		// Confirming both would archive one of them, depending on order.
		if m.Status == Unreviewed && has(ids, m.Corrects) {
			return nil, refuse("#%d says #%d is wrong; confirm one of them", m.ID, m.Corrects)
		}
		if tier == Perishable && m.Tier != Perishable {
			return nil, refuse("confirming can't give #%d an until; revise it with an until to make it perishable", m.ID)
		}
	}
	var out []Result
	for _, id := range ids {
		m, err := getLive(q, id)
		if err != nil {
			return nil, err
		}
		var res Result
		if tier != "" {
			t, err := tierOf(m.Scope, tier, untilFor(tier, m.Until), FromUser)
			if err != nil {
				return nil, err
			}
			m.Tier, m.Until = t, untilFor(t, m.Until)
		} else {
			pinKept(m)
		}
		moving := m.Status == Moving
		if m.Status == Unreviewed {
			if res.Archived, err = activate(q, now, m); err != nil {
				return nil, err
			}
		}
		m.ReinforcedAt = now
		if !moving {
			// A moving note's batch clock runs from its first confirmation.
			m.ConfirmedAt = now
		}
		m.Reinforced++
		if err := store.SaveMemory(q, m); err != nil {
			return nil, err
		}
		// Every note in this call holds, so none of them makes room for another.
		if res.Dropped, _, err = fit(q, now, keyOf(m), ids); err != nil {
			return nil, err
		}
		res.Note = *m
		out = append(out, res)
	}
	// Measured once every note is in, so each result says where its scope ends up.
	for i := range out {
		if out[i].Over, err = overage(q, now, keyOf(&out[i].Note)); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// pinKept gives a user-scope stow note the user keeps without naming a tier
// the default of any user note, pinned. It was saved aging only because a
// stow can't pin.
func pinKept(m *store.Memory) { m.Tier = keptTier(m) }

// keptTier is the tier m takes when the user keeps it without naming one.
func keptTier(m *store.Memory) string {
	if m.Scope == User && m.Source == FromStow && m.Status == Unreviewed && m.Tier == Aging {
		return Pinned
	}
	return m.Tier
}

// activate makes a worker's note active, archiving the note it says is
// wrong as replaced by it. A repo's test note goes to Moving instead. The
// caller saves m.
func activate(q store.Q, now int64, m *store.Memory) ([]store.Memory, error) {
	m.Status = Active
	if m.Category == Tests && m.Scope == Repo {
		m.Status = Moving
	}
	if m.Corrects == 0 {
		return nil, nil
	}
	old, err := store.GetMemory(q, m.Corrects)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	// The user may have pinned the note since the worker named it, and a
	// correction saved before Add refused protected targets may name one.
	if err != nil || old.Status == Archived || Protected(old) {
		return nil, err
	}
	if err := archive(q, now, old, fmt.Sprintf("replaced by #%d", m.ID), m.ID); err != nil {
		return nil, err
	}
	return []store.Memory{*old}, nil
}

// Protected says whether a worker's corrects may not name m: a note the user
// pinned or wrote. Confirming a correction archives its target, and a
// plausible one-line replacement of the user's own rule is easy to approve.
func Protected(m *store.Memory) bool {
	return m.Tier == Pinned || m.Source == FromUser
}

func uniq(ids []int64) []int64 {
	var out []int64
	for _, id := range ids {
		if !has(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func canonicalIDs(q store.Q, ids []int64) ([]int64, error) {
	var out []int64
	for _, id := range ids {
		target, err := store.MemoryID(q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, target)
	}
	return uniq(out), nil
}

// untilFor keeps a note's until only for a perishable tier.
func untilFor(tier, until string) string {
	if tier == Perishable {
		return until
	}
	return ""
}

// Forget archives notes at the word of by, ByUser or ByCaptain, and the
// reason says which. Nothing is deleted: list_memory with archived shows
// them, with why.
func Forget(q store.Q, now int64, ids []int64, why, by string) ([]store.Memory, error) {
	if by != ByUser && by != ByCaptain {
		return nil, refuse("notes are forgotten by %q or %q, not %q", ByUser, ByCaptain, by)
	}
	if len(ids) == 0 {
		return nil, refuse("name the notes to forget by id")
	}
	var err error
	if ids, err = canonicalIDs(q, ids); err != nil {
		return nil, err
	}
	var out []store.Memory
	for _, id := range uniq(ids) {
		m, err := getLive(q, id)
		if err != nil {
			return nil, err
		}
		reason := forgotten + by
		if m.Status == Unreviewed {
			reason = rejected + by
		}
		if why = strings.TrimSpace(why); why != "" {
			reason += ": " + why
		}
		if err := archive(q, now, m, reason, 0); err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, nil
}

var tierRank = map[string]int{Perishable: 0, Aging: 1, Pinned: 2}

// Revise replaces notes with one new note: one id corrects it, several
// merge them. The new note is the user's and active; the old ones are
// archived as replaced by it. Tier defaults to the strongest of theirs.
func Revise(q store.Q, now int64, ids []int64, text, tier, until string) (Result, error) {
	var res Result
	text, err := CheckText(text)
	if err != nil {
		return res, err
	}
	if len(ids) == 0 {
		return res, refuse("name the notes to replace by id")
	}
	if ids, err = canonicalIDs(q, ids); err != nil {
		return res, err
	}
	var olds []*store.Memory
	var seen []int64
	reinforced := 0
	for _, id := range ids {
		if has(seen, id) {
			continue
		}
		seen = append(seen, id)
		m, err := getLive(q, id)
		if err != nil {
			return res, err
		}
		if m.Status == Moving {
			// A revise saves an active note, which would put it back in briefs.
			return res, refuse("note #%d is pending a docs move, so it isn't revised: its docs lane moves its fact "+
				"into the repo's docs. forget_memory drops it", m.ID)
		}
		if len(olds) > 0 && keyOf(m) != keyOf(olds[0]) {
			return res, refuse("#%d and #%d are in different scopes; merge notes of one scope only", olds[0].ID, m.ID)
		}
		olds = append(olds, m)
		reinforced += m.Reinforced
	}
	k := keyOf(olds[0])
	if until, err = CheckUntil(until); err != nil {
		return res, err
	}
	if tier == "" && until == "" {
		for _, m := range olds {
			// Revising a pending stow note keeps it, as Confirm does.
			if t := keptTier(m); tier == "" || tierRank[t] > tierRank[tier] {
				tier = t
			}
		}
		for _, m := range olds {
			if until == "" && m.Tier == Perishable {
				until = m.Until
			}
		}
		until = untilFor(tier, until)
	}
	if tier, err = tierOf(k.scope, tier, until, FromUser); err != nil {
		return res, err
	}
	norm := Normalize(text)
	same, err := find(q, k, norm, ids)
	if err != nil {
		return res, err
	}
	if same != nil {
		return res, refuse("that text is already note #%d; include #%d in the ids to merge them", same.ID, same.ID)
	}
	m := store.Memory{Scope: k.scope, Repo: k.repo, Text: text, Norm: norm, Tier: tier, Until: until, Status: Active,
		Source: FromUser, CreatedAt: now, ReinforcedAt: now, Reinforced: reinforced, WorkspaceID: k.ws}
	if err := store.InsertMemory(q, &m); err != nil {
		return res, err
	}
	if err := checkSize(q, &m); err != nil {
		return res, err
	}
	for _, old := range olds {
		if err := archive(q, now, old, fmt.Sprintf("replaced by #%d", m.ID), m.ID); err != nil {
			return res, err
		}
		res.Archived = append(res.Archived, *old)
	}
	if res.Dropped, res.Over, err = fit(q, now, k, []int64{m.ID}); err != nil {
		return res, err
	}
	res.Note = m
	return res, nil
}

// Order sorts notes as briefs and listings show them: pinned first, then
// the most recently reinforced.
func Order(ms []store.Memory) {
	sort.SliceStable(ms, func(i, j int) bool {
		pi, pj := ms[i].Tier == Pinned, ms[j].Tier == Pinned
		if pi != pj {
			return pi
		}
		if ms[i].ReinforcedAt != ms[j].ReinforcedAt {
			return ms[i].ReinforcedAt > ms[j].ReinforcedAt
		}
		return ms[i].ID < ms[j].ID
	})
}
