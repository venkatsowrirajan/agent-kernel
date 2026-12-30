package dash

import (
	"database/sql"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

const memRepo = "github.com/o/r"

// memRig is a rig over a real ak.db, whose writes go through w.
type memRig struct {
	*rig
	w *store.Store
}

func newMemRig(t *testing.T) *memRig {
	t.Helper()
	h := testenv.NewHome(t)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r := newRig(t)
	r.srv.cfg.DB = h.DBPath()
	h.CheckDB(t, r.srv.cfg.DB)
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.srv.close(); w.Close() })
	r.srv.cfg.Write = func(f func(*sql.Tx) error) error { return w.Tx(f) }
	return &memRig{r, w}
}

func (m *memRig) now() int64 { return m.clock.Unix() }

// page refreshes the snapshot, as Run would, then renders the Memory tab.
func (m *memRig) memPage() string {
	m.t.Helper()
	m.srv.refresh(m.t.Context(), true)
	if err := m.srv.live.err; err != nil {
		m.t.Fatal(err)
	}
	return m.page("/memory")
}

func (m *memRig) add(n memory.Note) store.Memory {
	m.t.Helper()
	res, err := memory.Add(m.w.DB, m.now(), n)
	if err != nil {
		m.t.Fatal(err)
	}
	return res.Note
}

func (m *memRig) note(id int64) *store.Memory {
	m.t.Helper()
	n, err := store.GetMemory(m.w.DB, id)
	if err != nil {
		m.t.Fatal(err)
	}
	return n
}

// hashOf is the guard the page rendered for note id.
func hashOf(t *testing.T, page string, id int64) string {
	t.Helper()
	re := regexp.MustCompile(`data-note="` + strconv.FormatInt(id, 10) + `" data-hash="([0-9a-f]+)"`)
	sub := re.FindStringSubmatch(page)
	if sub == nil {
		t.Fatalf("the page has no row for note %d", id)
	}
	return sub[1]
}

func (m *memRig) act(verb string, id int64, hash, text string) (int, string) {
	m.t.Helper()
	w := m.do(req{method: "POST", path: "/memory/act", form: url.Values{"verb": {verb},
		"note": {strconv.FormatInt(id, 10)}, "hash": {hash}, "text": {text}}})
	return w.Code, w.Body.String()
}

// rows is every note as stored, so a test can see that nothing changed.
func (m *memRig) rows() []store.Memory {
	m.t.Helper()
	ms, err := store.ListMemory(m.w.DB, store.MemoryFilter{})
	if err != nil {
		m.t.Fatal(err)
	}
	return ms
}

func briefShows(t *testing.T, q store.Q, now, id int64) bool {
	t.Helper()
	set, err := memory.Load(q, memRepo, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, shown, _ := set.Section(now)
	for _, s := range shown {
		if s == id {
			return true
		}
	}
	return false
}

// Notes render in their groups, a worker's quoted, with the actions their
// state allows, and buttons stay off until the page script turns them on.
func TestMemoryTabRenders(t *testing.T) {
	m := newMemRig(t)
	mine := m.add(memory.Note{Scope: memory.User, Text: `<script>alert(1)</script> javascript:alert(2)`})
	repoNote := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "**run** tests \x1b[31malone"})
	worker := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: `<img src=x onerror=alert(3)> [x](javascript:y)`,
		Source: memory.FromWorker, LaneID: "lw1"})
	gone := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "old fact"})
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{gone.ID}, "", memory.ByUser); err != nil {
		t.Fatal(err)
	}
	body := m.memPage()
	quote := `&lt;img src=x onerror=alert(3)&gt; [x](javascript:y)`
	for _, want := range []string{`name="viewport"`, `href="/static/memory.css"`, `src="/static/memory.js"`,
		`<section class="purple" data-filter="unreviewed">`, `use href="#i-bell"/></svg>Fresh from workers <span class="count calm">1</span></h2>`,
		`<details class="folded" data-filter="you"><summary>Your notes <span class="count calm">1</span><span class="budget"><span class="meter" aria-hidden="true"><i class="w`,
		`<details class="folded" data-filter="repos"><summary>Repo notes <span class="count calm">1 repo</span></summary>`,
		`<select id="memrepo"><option value="github.com/o/r" title="github.com/o/r" selected>o/r (1)</option></select>`,
		`<h3 title="github.com/o/r">o/r<span class="budget">`,
		`<details class="folded" data-filter="archived"><summary>Archived (1)</summary>`,
		`<span class="t note quoted untrusted words" data-who="a worker's words">` + quote + `</span>`,
		`<blockquote class="q untrusted words" data-who="a worker's words">` + quote + `</blockquote>`,
		`<span class="t note">&lt;script&gt;alert(1)&lt;/script&gt; javascript:alert(2)</span>`, `lane <span class="id">lw1</span>`,
		`<span class="chip-s">New</span>#` + strconv.FormatInt(worker.ID, 10) + ` · from lw1 · saved today · a worker&#39;s words</span>`,
		`<span class="chip-s">Archived</span>#` + strconv.FormatInt(gone.ID, 10) + ` · archived: forgotten by the user, today · your words`,
		"<dt>Scope</dt><dd>yours, in every repo</dd>", "<dt>Scope</dt><dd>o/r</dd>", "<dt>Tier</dt><dd>aging</dd>",
		"Actions need JavaScript", `data-act="on"`, "Briefs draw on 2 notes. 1 fresh from a worker waits for you.",
		"<dt>Restore</dt><dd>Risk low, reversible: brings your own note back, and forget archives it again.</dd>",
		"<dt>Confirm</dt><dd>Risk medium, puts a worker&#39;s words in every later brief in that repo.</dd>",
		"<dt>Forget</dt><dd>Risk ", "<dt>Revise</dt><dd>Risk ",
		`<div class="act"><button type="button" class="btn" data-open hidden>Confirm…</button></div>`,
		"Forget archives a note and deletes nothing.", `<p class="notice" id="memflash" role="status" hidden></p>`,
		"Drafts kept from notes archived or replaced while you revised them."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"<script>alert", "<img", `href="javascript`, "\x1b", "<strong>", "<table", "<tr"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page renders %q", bad)
		}
	}
	if strings.Contains(body, `data-verb="confirm" >`) || regexp.MustCompile(`data-verb="\w+">`).MatchString(body) {
		t.Error("a button renders enabled before the page script runs")
	}
	// Each card offers what its state allows, and only a note waiting on
	// you has Confirm on its face.
	card := func(id int64) string {
		return regexp.MustCompile(`(?s)data-note="` + strconv.FormatInt(id, 10) + `".*?</article>`).FindString(body)
	}
	verbs := func(id int64) string {
		var out []string
		for _, v := range regexp.MustCompile(`data-verb="(\w+)"`).FindAllStringSubmatch(card(id), -1) {
			out = append(out, v[1])
		}
		return strings.Join(out, " ")
	}
	for id, want := range map[int64]string{mine.ID: "revise forget save cancel", repoNote.ID: "revise forget save cancel",
		worker.ID: "confirm revise forget save cancel", gone.ID: "restore"} {
		if got := verbs(id); got != want {
			t.Errorf("note %d offers %q, want %q", id, got, want)
		}
		if face := strings.Contains(card(id), "data-open"); face != (id == worker.ID) {
			t.Errorf("note %d has Confirm on its face: %v", id, face)
		}
	}
	if tone := regexp.MustCompile(`<article class="card (\w+)" id="note-` + strconv.FormatInt(repoNote.ID, 10)).FindStringSubmatch(body); tone == nil || tone[1] != "grey" {
		t.Errorf("a fresh repo note's tone: %v", tone)
	}
	// A pinned note due a review offers Confirm.
	if _, err := memory.Confirm(m.w.DB, m.now(), []int64{repoNote.ID}, memory.Pinned); err != nil {
		t.Fatal(err)
	}
	m.clock = m.clock.Add(memory.PinnedReviewDays * 86400e9)
	body = m.memPage()
	if !strings.Contains(body, "due a review") || verbs(repoNote.ID) != "confirm revise forget save cancel" ||
		!strings.Contains(card(repoNote.ID), "data-open") {
		t.Errorf("a pinned note due a review: %q", verbs(repoNote.ID))
	}
	// It turns its card and its repo's section amber.
	for _, want := range []string{`<section class="amber" data-filter="repo:github.com/o/r" data-repo="github.com/o/r">`,
		`<article class="card amber" id="note-` + strconv.FormatInt(repoNote.ID, 10) + `"`,
		`<span class="chip-s">Due a review</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page of a note due a review lacks %q", want)
		}
	}

	// Without a write path the page says it is read-only.
	m.srv.cfg.Write = nil
	if body := m.page("/memory"); !strings.Contains(body, "can't change notes") || !strings.Contains(body, `data-act="off"`) {
		t.Error("a read-only server doesn't say so")
	}
	if code, _ := m.act(VerbForget, mine.ID, "x", ""); code != http.StatusServiceUnavailable {
		t.Errorf("a forget on a read-only server: %d", code)
	}
}

// Forget archives, restore brings the text back under a new id, revise
// and confirm work, and nothing is deleted.
func TestMemoryActions(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "use -p 1"})
	page := m.memPage()
	fw := m.do(req{method: "POST", path: "/memory/act", form: url.Values{"verb": {VerbForget},
		"note": {strconv.FormatInt(n.ID, 10)}, "hash": {hashOf(t, page, n.ID)}}})
	if fw.Code != http.StatusOK || m.note(n.ID).Status != memory.Archived {
		t.Fatalf("forget: %d, status %s", fw.Code, m.note(n.ID).Status)
	}
	page = m.memPage()
	// The forget's reply carries the hash Undo restores with.
	if got := fw.Header().Get(UndoHeader); got != hashOf(t, page, n.ID) {
		t.Errorf("the forget's undo hash is %q, want the archived note's %q", got, hashOf(t, page, n.ID))
	}
	// Each reply carries the note's hash after the action, which the
	// page compares with the hash it sent.
	if got := fw.Header().Get(HashHeader); got != hashOf(t, page, n.ID) {
		t.Errorf("the forget's hash is %q, want the archived note's %q", got, hashOf(t, page, n.ID))
	}
	w := m.do(req{method: "POST", path: "/memory/act", form: url.Values{"verb": {VerbRestore},
		"note": {strconv.FormatInt(n.ID, 10)}, "hash": {hashOf(t, page, n.ID)}}})
	if w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get(HashHeader); got != hashOf(t, page, n.ID) {
		t.Errorf("the restore's hash is %q, want the archived note's %q, which a restore leaves be", got, hashOf(t, page, n.ID))
	}
	ms := m.rows()
	if len(ms) != 2 || ms[0].Status != memory.Archived || ms[1].Status != memory.Active || ms[1].Text != n.Text {
		t.Fatalf("after restore: %+v", ms)
	}
	if want := "Restored note " + strconv.FormatInt(n.ID, 10) + " as note " + strconv.FormatInt(ms[1].ID, 10) + "."; w.Body.String() != want {
		t.Errorf("restore says %q, want %q", w.Body.String(), want)
	}
	// A second click on the same Restore finds the text live already.
	if code, body := m.act(VerbRestore, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusConflict ||
		!strings.Contains(body, "already note") {
		t.Errorf("a second restore: %d %s", code, body)
	}

	page = m.memPage()
	if code, _ := m.act(VerbRevise, ms[1].ID, hashOf(t, page, ms[1].ID), "use -p 1 in CI"); code != http.StatusOK {
		t.Fatalf("revise: %d", code)
	}
	ms = m.rows()
	if len(ms) != 3 || ms[2].Text != "use -p 1 in CI" || ms[1].ReplacedBy != ms[2].ID {
		t.Fatalf("after revise: %+v", ms)
	}
	page = m.memPage()
	if code, body := m.act(VerbRevise, ms[2].ID, hashOf(t, page, ms[2].ID), " "); code != http.StatusConflict ||
		!strings.Contains(body, "the note is empty") {
		t.Errorf("an empty revise: %d %s", code, body)
	}
	for _, bad := range []url.Values{{"verb": {"delete"}, "note": {"1"}, "hash": {"x"}},
		{"verb": {VerbForget}, "note": {"x"}, "hash": {"x"}}, {"verb": {VerbForget}, "note": {"1"}}} {
		if w := m.do(req{method: "POST", path: "/memory/act", form: bad}); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, w.Code)
		}
	}
	if len(m.rows()) != 3 {
		t.Fatal("a refused action changed the notes")
	}
}

// An edit after a revise, or after a tier change from the CLI, is refused
// and changes nothing. A worker using the note doesn't trip the guard.
func TestMemoryStaleGuard(t *testing.T) {
	m := newMemRig(t)
	a := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact a"})
	b := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact b"})
	c := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "fact c"})
	page := m.memPage()

	if _, err := memory.Revise(m.w.DB, m.now(), []int64{a.ID}, "fact a, revised", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Confirm(m.w.DB, m.now(), []int64{b.ID}, memory.Pinned); err != nil {
		t.Fatal(err)
	}
	before := m.rows()
	for _, id := range []int64{a.ID, b.ID} {
		for _, verb := range []string{VerbForget, VerbRevise, VerbConfirm} {
			code, body := m.act(verb, id, hashOf(t, page, id), "new text")
			if code != http.StatusPreconditionFailed || body != "note "+strconv.FormatInt(id, 10)+" changed since you looked" {
				t.Errorf("%s on changed note %d: %d %q", verb, id, code, body)
			}
		}
	}
	if after := m.rows(); len(after) != len(before) {
		t.Fatalf("a refused edit inserted a note")
	} else {
		for i := range after {
			if after[i] != before[i] {
				t.Errorf("a refused edit changed note %d: %+v", after[i].ID, after[i])
			}
		}
	}

	m.clock = m.clock.Add(3600e9)
	if done, err := memory.Reinforce(m.w.DB, m.now(), []int64{c.ID}, memRepo, 0); err != nil || len(done) != 1 {
		t.Fatalf("reinforce: %v %v", done, err)
	}
	if code, body := m.act(VerbForget, c.ID, hashOf(t, page, c.ID), ""); code != http.StatusOK {
		t.Fatalf("forget after a worker used the note: %d %s", code, body)
	}
}

// A restored forgotten worker note comes back unreviewed, still the
// worker's and quoted, rated medium, and stays out of the next brief until
// it is confirmed.
func TestRestoreWorkerNote(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "flaky upload test passes with GOMAXPROCS=1",
		Source: memory.FromWorker, LaneID: "l2bfefd"})
	page := m.memPage()
	if code, _ := m.act(VerbForget, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusOK {
		t.Fatalf("forget: %d", code)
	}
	if m.note(n.ID).ArchiveReason != "rejected by the user" {
		t.Fatalf("reason %q", m.note(n.ID).ArchiveReason)
	}
	page = m.memPage()
	notes := m.srv.snapshot().Notes
	row := notes.Archived.Notes[0]
	if row.ID != n.ID || len(row.Actions) != 1 || row.Actions[0].Risk.Level != Medium {
		t.Fatalf("archived row = %+v", row)
	}
	if !strings.Contains(page, "<dt>Restore</dt><dd>Risk medium, puts a worker&#39;s words back on the path to every later brief") {
		t.Error("the page doesn't rate restoring a worker's note medium")
	}
	if code, body := m.act(VerbRestore, n.ID, hashOf(t, page, n.ID), ""); code != http.StatusOK ||
		!strings.Contains(body, "It's still a worker's note, so it reaches a brief only once you confirm it.") {
		t.Fatalf("restore: %d %q", code, body)
	}
	ms := m.rows()
	back := ms[len(ms)-1]
	if back.ID == n.ID || back.Status != memory.Unreviewed || back.Source != memory.FromWorker ||
		back.LaneID != "l2bfefd" || back.Text != n.Text {
		t.Fatalf("restored = %+v", back)
	}
	if briefShows(t, m.w.DB, m.now(), back.ID) {
		t.Fatal("the next brief carries the restored note before it is confirmed")
	}
	page = m.memPage()
	quoted := `<blockquote class="q untrusted words" data-who="a worker's words">` + n.Text + `</blockquote>`
	if !strings.Contains(page, `id="note-`+strconv.FormatInt(back.ID, 10)+`"`) || strings.Count(page, quoted) != 2 {
		t.Error("the restored note doesn't render quoted beside its archived copy")
	}
	if code, _ := m.act(VerbConfirm, back.ID, hashOf(t, page, back.ID), ""); code != http.StatusOK {
		t.Fatalf("confirm: %d", code)
	}
	if !briefShows(t, m.w.DB, m.now(), back.ID) {
		t.Fatal("the confirmed note isn't in the next brief")
	}
}

// Wrong credentials, Host or Origin get 403 and change nothing, and a
// client with only the read cookie can read the tab but not act.
func TestMemoryActionSecurity(t *testing.T) {
	m := newMemRig(t)
	n := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a fact"})
	page := m.memPage()
	form := url.Values{"verb": {VerbForget}, "note": {strconv.FormatInt(n.ID, 10)}, "hash": {hashOf(t, page, n.ID)}}
	p := strconv.Itoa(port)
	for _, q := range []req{
		{name: "cookie only", secret: "-"},
		{name: "wrong secret", secret: "nope"},
		{name: "no cookie", cookie: "-"},
		{name: "wrong cookie", cookie: "nope"},
		{name: "no origin", origin: "-"},
		{name: "foreign origin", origin: "http://evil.example"},
		{name: "rebound host", host: "evil.example:" + p, origin: "http://evil.example:" + p},
		{name: "other port", host: "127.0.0.1:1", origin: "http://127.0.0.1:1"},
	} {
		q.method, q.path, q.form = "POST", "/memory/act", form
		if w := m.do(q); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", q.name, w.Code)
		}
	}
	if ms := m.rows(); len(ms) != 1 || ms[0].Status != memory.Active {
		t.Fatalf("a refused request changed the notes: %+v", ms)
	}
	if w := m.do(req{method: "GET", path: "/memory", secret: "-", origin: "-"}); w.Code != http.StatusOK ||
		strings.Contains(w.Body.String(), m.srv.action) {
		t.Errorf("cookie-only GET /memory: %d", w.Code)
	}
	if w := m.do(req{method: "GET", path: "/memory/act"}); w.Code != http.StatusNotFound {
		t.Errorf("GET /memory/act: %d", w.Code)
	}
}

// The small-screen rules on this page: every button and the repo menu is at least
// 44 px tall at phone width, a card's face is 44 px everywhere, long words
// wrap rather than scroll sideways, the meter has a class for every 5
// percent step, and no :hover shows or hides anything.
func TestMemoryCSSSmallScreens(t *testing.T) {
	b, err := fs.ReadFile(assets, "static/memory.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	_, phone, ok := strings.Cut(css, "@media (max-width: 640px)")
	if !ok {
		t.Fatal("memory.css has no phone query")
	}
	if !strings.Contains(phone, ".mem .btn, .flashes .btn, .mem select { min-height: 44px; }") {
		t.Error("memory.css's phone rules don't make buttons and the repo menu 44 px tall")
	}
	for _, want := range []string{"min-height: 44px; padding: 0 20px 0 46px;", "min-height: 88px", "overflow-wrap: anywhere",
		".mem .folded > summary { cursor: pointer; min-height: 44px;"} {
		if !strings.Contains(css, want) {
			t.Errorf("memory.css lacks %q", want)
		}
	}
	for i := 1; i <= 20; i++ {
		if want := fmt.Sprintf(".mem .meter .w%d { width: %d%%; }", i, i*5); !strings.Contains(css, want) {
			t.Errorf("memory.css lacks %q", want)
		}
	}
	if bad := hoverToggles(css); bad != "" {
		t.Errorf("memory.css: %s changes display or visibility on hover", bad)
	}
}

// Each group's header measures its notes against the budget that applies:
// the environment's for your notes, and a repo's own memory_budget for its.
func TestMemoryGroupBudgets(t *testing.T) {
	t.Setenv(memory.EnvUserBudget, "7000")
	m := newMemRig(t)
	if err := store.InsertRepo(m.w.DB, &store.Repo{Name: "r", Path: "/src/r", Origin: "https://" + memRepo,
		Config: `{"memory_budget":15000}`}); err != nil {
		t.Fatal(err)
	}
	mine := m.add(memory.Note{Scope: memory.User, Text: "my note"})
	theirs := m.add(memory.Note{Scope: memory.Repo, Repo: memRepo, Text: "a repo note"})
	page := m.memPage()
	for _, c := range []struct {
		n      store.Memory
		budget string
	}{{mine, "7000"}, {theirs, "15000"}} {
		want := "</i></span>" + strconv.Itoa(memory.Size([]store.Memory{c.n})) + " of " + c.budget + " bytes</span>"
		if !strings.Contains(page, want) {
			t.Errorf("no header says %q", want)
		}
	}
}

// Each note's face: its tone, chip and status line by state, and each
// group's tone and meter bucket.
func TestMemoryFaces(t *testing.T) {
	for _, c := range []struct {
		name             string
		r                MemoryRow
		tone, chip, line string
	}{
		{"unreviewed", MemoryRow{ID: 65, New: true, Worker: true, Lane: "lec22aa", Tier: memory.Aging, Saved: "today"},
			"purple", "New", "#65 · from lec22aa · saved today · a worker's words"},
		{"review", MemoryRow{ID: 51, Review: true, Tier: memory.Pinned, Confirmed: "92 days ago"},
			"amber", "Due a review", "#51 · confirmed 92 days ago · your words"},
		{"pinned", MemoryRow{ID: 12, Tier: memory.Pinned, Confirmed: "today"}, "violet", "Pinned", "#12 · confirmed today · your words"},
		{"aging", MemoryRow{ID: 7, Tier: memory.Aging, Confirmed: "yesterday", Worker: true}, "grey", "Aging",
			"#7 · confirmed yesterday · a worker's words"},
		{"perishable", MemoryRow{ID: 8, Tier: memory.Perishable, Confirmed: "today"}, "grey", "Perishable", "#8 · confirmed today · your words"},
		{"archived", MemoryRow{ID: 38, Tier: memory.Pinned, Archived: "rejected by the user, 3 days ago", Worker: true},
			"grey", "Archived", "#38 · archived: rejected by the user, 3 days ago · a worker's words"},
	} {
		if tone, chip, line := c.r.Tone(), c.r.Chip(), c.r.Status(); tone != c.tone || chip != c.chip || line != c.line {
			t.Errorf("%s: %q %q %q, want %q %q %q", c.name, tone, chip, line, c.tone, c.chip, c.line)
		}
	}
	for _, c := range []struct {
		g    NoteGroup
		tone string
	}{
		{NoteGroup{Filter: "unreviewed"}, "purple"},
		{NoteGroup{Filter: "you"}, "violet"},
		{NoteGroup{Filter: "repo:r", Notes: []MemoryRow{{}}}, "grey"},
		{NoteGroup{Filter: "repo:r", Notes: []MemoryRow{{}, {Review: true}}}, "amber"},
		{NoteGroup{Filter: "archived"}, "grey"},
	} {
		if got := c.g.Tone(); got != c.tone {
			t.Errorf("group %s with %d notes: tone %s, want %s", c.g.Filter, len(c.g.Notes), got, c.tone)
		}
	}
	for _, c := range []struct{ size, budget, want int }{
		{0, 6000, 0}, {1, 6000, 0}, {149, 6000, 0}, {150, 6000, 1}, {3681, 6000, 12}, {5999, 6000, 20},
		{6000, 6000, 20}, {9000, 6000, 20}, {10, 0, 0},
	} {
		if got := meter(c.size, c.budget); got != c.want {
			t.Errorf("meter(%d, %d) = %d, want %d", c.size, c.budget, got, c.want)
		}
	}
}

// The hello line counts the notes briefs draw on and the workers' notes
// waiting for you.
func TestMemoryHello(t *testing.T) {
	live, fresh := MemoryRow{}, MemoryRow{New: true}
	for _, c := range []struct {
		groups []NoteGroup
		want   string
	}{
		{nil, ""},
		{[]NoteGroup{{Notes: []MemoryRow{live}}}, "Briefs draw on 1 note."},
		{[]NoteGroup{{Notes: []MemoryRow{fresh}}}, "Briefs draw on 0 notes. 1 fresh from a worker waits for you."},
		{[]NoteGroup{{Notes: []MemoryRow{fresh, fresh}}, {Notes: []MemoryRow{live, live}}},
			"Briefs draw on 2 notes. 2 fresh from workers wait for you."},
	} {
		if got := (&Notes{Groups: c.groups}).Hello(); got != c.want {
			t.Errorf("Hello() = %q, want %q", got, c.want)
		}
	}
}

// A workspace's notes get a group of their own, named for the workspace.
func TestNotesWorkspaceGroup(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/ak.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w := &store.Workspace{Name: "work", CreatedAt: 1}
	if err := store.AddWorkspace(s.DB, t.TempDir(), w); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Add(s.DB, 100, memory.Note{Scope: memory.Workspace, WorkspaceID: w.ID, Text: "Use the work account."}); err != nil {
		t.Fatal(err)
	}
	n, err := notesOf(s.DB, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Groups) != 1 || n.Groups[0].Title != "workspace work" || n.Groups[0].Budget != "27 of 4000 bytes" ||
		n.Groups[0].Notes[0].Scope != "workspace work" {
		t.Fatalf("groups %+v", n.Groups)
	}
}

// A repo shows as owner/repo with its host apart. A key that isn't
// host/owner/repo stays whole.
func TestRepoName(t *testing.T) {
	for _, c := range []struct{ key, name, host string }{
		{"github.com/venkatsowrirajan/agent-kernel", "venkatsowrirajan/agent-kernel", "github.com"},
		{"gitlab.example.com/group/sub/repo", "group/sub/repo", "gitlab.example.com"},
		{"/src/agent-kernel", "/src/agent-kernel", ""},
		{"local/repo", "local/repo", ""},
		{"github.com/solo", "github.com/solo", ""},
	} {
		if name, host := RepoName(c.key); name != c.name || host != c.host {
			t.Errorf("RepoName(%q) = %q, %q, want %q, %q", c.key, name, host, c.name, c.host)
		}
	}
}

// The repo picker starts on the repo with the most notes fresh from
// workers, else the first repo.
func TestNotesDefaultRepo(t *testing.T) {
	s, err := store.Open(t.TempDir() + "/ak.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	add := func(repo, text, source string) {
		if _, err := memory.Add(s.DB, 100, memory.Note{Scope: memory.Repo, Repo: repo, Text: text, Source: source}); err != nil {
			t.Fatal(err)
		}
	}
	pick := func() string {
		n, err := notesOf(s.DB, 100)
		if err != nil {
			t.Fatal(err)
		}
		return n.DefaultRepo
	}
	add("github.com/a/one", "a fact about one", memory.FromUser)
	add("github.com/b/two", "a fact about two", memory.FromUser)
	if got := pick(); got != "github.com/a/one" {
		t.Errorf("with nothing fresh the picker starts on %q, want the first repo", got)
	}
	add("github.com/b/two", "a worker's fact about two", memory.FromWorker)
	if got := pick(); got != "github.com/b/two" {
		t.Errorf("the picker starts on %q, want the repo with a fresh note", got)
	}
}
