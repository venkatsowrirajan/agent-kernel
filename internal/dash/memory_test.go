package dash

import (
	"database/sql"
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
	set, err := memory.Load(q, memRepo)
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
	if _, err := memory.Forget(m.w.DB, m.now(), []int64{gone.ID}, ""); err != nil {
		t.Fatal(err)
	}
	body := m.memPage()
	for _, want := range []string{`name="viewport"`, `href="/static/memory.css"`, `src="/static/memory.js"`,
		`<h2>Unreviewed, from workers</h2>`, `<h2>Your notes <span class="small">·`, `<h2>github.com/o/r <span`,
		`<h2>Archived</h2>`, `data-filter="archived" aria-pressed="false">Archived (1)`,
		`<blockquote class="untrusted" data-who="a worker's words">&lt;img src=x onerror=alert(3)&gt; [x](javascript:y)</blockquote>`,
		`&lt;script&gt;alert(1)&lt;/script&gt; javascript:alert(2)`, `lane <span class="lid">lw1</span>`,
		"Actions need JavaScript", `data-act="on"`,
		"Restore: risk low, reversible: brings your own note back, and forget archives it again.",
		"Confirm: risk medium, puts a worker&#39;s words in every later brief in that repo."} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"<script>alert", "<img", `href="javascript`, "\x1b", "<strong>"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page renders %q unescaped", bad)
		}
	}
	if strings.Contains(body, `data-verb="confirm" >`) || regexp.MustCompile(`data-verb="\w+">`).MatchString(body) {
		t.Error("a button renders enabled before the page script runs")
	}
	// Each row offers what its state allows.
	verbs := func(id int64) string {
		row := regexp.MustCompile(`(?s)data-note="` + strconv.FormatInt(id, 10) + `".*?</tr>`).FindString(body)
		var out []string
		for _, v := range regexp.MustCompile(`data-verb="(\w+)"`).FindAllStringSubmatch(row, -1) {
			out = append(out, v[1])
		}
		return strings.Join(out, " ")
	}
	for id, want := range map[int64]string{mine.ID: "revise forget save cancel", repoNote.ID: "revise forget save cancel",
		worker.ID: "confirm revise forget save cancel", gone.ID: "restore"} {
		if got := verbs(id); got != want {
			t.Errorf("note %d offers %q, want %q", id, got, want)
		}
	}
	// The Decisions card for a worker's note carries the same guard.
	if d := noteCard(*m.note(worker.ID)); d.NoteHash != hashOf(t, body, worker.ID) {
		t.Errorf("the Decisions card's hash %s differs from the Memory tab's", d.NoteHash)
	}

	// An aging note due a check offers Confirm.
	m.clock = m.clock.Add(memory.StaleDays * 86400e9)
	body = m.memPage()
	if !strings.Contains(body, "check it still holds") || verbs(repoNote.ID) != "confirm revise forget save cancel" {
		t.Errorf("a stale note: %q", verbs(repoNote.ID))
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
	code, _ := m.act(VerbForget, n.ID, hashOf(t, page, n.ID), "")
	if code != http.StatusOK || m.note(n.ID).Status != memory.Archived {
		t.Fatalf("forget: %d, status %s", code, m.note(n.ID).Status)
	}
	page = m.memPage()
	w := m.do(req{method: "POST", path: "/memory/act", form: url.Values{"verb": {VerbRestore},
		"note": {strconv.FormatInt(n.ID, 10)}, "hash": {hashOf(t, page, n.ID)}}})
	if w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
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
	if done, err := memory.Reinforce(m.w.DB, m.now(), []int64{c.ID}, memRepo); err != nil || len(done) != 1 {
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
	if !strings.Contains(page, "Restore: risk medium, puts a worker&#39;s words back on the path to every later brief") {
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
	quoted := `<blockquote class="untrusted" data-who="a worker's words">` + n.Text + `</blockquote>`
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

// The small-screen rules on this page: each note is a card below the
// desktop width, every control is at least 44 px tall at phone width, long
// words wrap rather than scroll sideways, and no :hover shows or hides one.
func TestMemoryCSSSmallScreens(t *testing.T) {
	b, err := fs.ReadFile(assets, "static/memory.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	base, _, ok := strings.Cut(css, "@media")
	if !ok {
		t.Fatal("memory.css has no desktop query")
	}
	for _, want := range []string{
		".mem button{", "min-height:44px", ".mem textarea{", "min-height:88px",
		".mem table.stack,.mem table.stack tbody,.mem table.stack tr,.mem table.stack td{display:block;width:100%}",
		".mem table.stack tr:first-child{display:none}", "overflow-wrap:anywhere",
	} {
		if !strings.Contains(base, want) {
			t.Errorf("memory.css's phone rules lack %q", want)
		}
	}
	if regexp.MustCompile(`min-height:([0-3]?[0-9]|4[0-3])px`).MatchString(css) {
		t.Error("memory.css sets a control under 44 px tall")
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
		want := "· " + strconv.Itoa(memory.Size([]store.Memory{c.n})) + " of " + c.budget + " bytes"
		if !strings.Contains(page, want) {
			t.Errorf("no header says %q", want)
		}
	}
}
