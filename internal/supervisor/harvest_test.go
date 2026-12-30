package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/transcript"
)

// transcriptStub is a stub whose harness keeps a Claude Code transcript
// under dir, named for the session.
type transcriptStub struct {
	*stub.Adapter
	dir string
}

func (a *transcriptStub) TranscriptPath(s adapter.LaunchSpec) string {
	return filepath.Join(a.dir, s.HarnessSessionID+".jsonl")
}

func (a *transcriptStub) TranscriptFormat() string { return string(transcript.Claude) }

// newTranscriptEnv is a supervisor whose default harness keeps transcripts,
// with the stub harness "plain", which keeps none.
func newTranscriptEnv(t *testing.T, tweak func(*Config)) (*env, string) {
	dir := t.TempDir()
	plain := &screenStub{Adapter: &stub.Adapter{Capability: hooked}, name: "plain"}
	e := newEnv(t, hooked, func(c *Config) {
		c.Adapter = &transcriptStub{Adapter: c.Adapter.(*stub.Adapter), dir: dir}
		c.Harnesses = []adapter.Adapter{plain}
		if tweak != nil {
			tweak(c)
		}
	})
	t.Cleanup(func() {
		for _, r := range plain.Launches() {
			r.Crash()
		}
	})
	return e, dir
}

// A run records the transcript its harness will write, and a run on a
// harness that keeps none records "".
func TestRunTranscript(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	kept := e.submit("task")
	none := e.submitHarness("task", "plain")
	e.tick()
	r := e.run(e.lane(kept).CurrentRunID)
	if want := filepath.Join(dir, r.HarnessSessionID+".jsonl"); r.HarnessSessionID == "" || r.Transcript != want {
		t.Fatalf("run transcript %q, want %q", r.Transcript, want)
	}
	if r := e.run(e.lane(none).CurrentRunID); r.ID == 0 || r.Transcript != "" {
		t.Fatalf("plain harness run %d transcript %q, want none", r.ID, r.Transcript)
	}
}

// endedRun records an ended run of lane id on transcript path, with model
// asked for, from started to ended.
func (e *env) endedRun(id string, inc int, path, model string, started, ended int64) int64 {
	e.t.Helper()
	r := &store.Run{LaneID: id, Incarnation: inc, Token: randHex(8), Adapter: e.sv.cfg.Adapter.Name(),
		Phase: store.PhaseExited, StartedAt: started, Model: model, Transcript: path}
	if err := store.InsertRun(e.sv.S.DB, r); err != nil {
		e.t.Fatal(err)
	}
	r.EndedAt, r.ExitConfirmed = ended, true
	if err := store.SaveRun(e.sv.S.DB, r); err != nil {
		e.t.Fatal(err)
	}
	return r.ID
}

// doneLane records a lane that is done, so no tick launches it.
func (e *env) doneLane(id string) {
	e.t.Helper()
	if err := store.InsertLane(e.sv.S.DB, &store.Lane{ID: id, Repo: e.repo, Title: "t", State: "done",
		Pack: "dev"}); err != nil {
		e.t.Fatal(err)
	}
}

// harvested ticks until run id's usage is stored, and returns it.
func (e *env) harvested(id int64) *store.RunUsage {
	e.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		e.tickOnce()
		if u, err := store.GetRunUsage(e.sv.S.DB, id); err == nil {
			return u
		}
	}
	e.t.Fatalf("run %d's usage was never stored", id)
	return nil
}

// fixture copies transcript fixture name into the test's dir as as.
func fixture(t *testing.T, dir, name, as string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "transcript", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, as)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The fixture session's two runs: the first ends at 10:10, the second at
// 11:00 on 2026-12-29.
const (
	fixtureStart   = 1798538400 // 10:00
	fixtureFirst   = 1798539000 // 10:10
	fixtureResumed = 1798539600 // 10:20
	fixtureSecond  = 1798542000 // 11:00
)

// A session resumed across two runs gives each run its own share of the
// file, and the shares add up to the whole. Reading again adds nothing.
func TestHarvestResumedSession(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	path := fixture(t, dir, "claude-usage.jsonl", "s.jsonl")
	e.doneLane("l1")
	first := e.endedRun("l1", 1, path, "", fixtureStart, fixtureFirst)
	second := e.endedRun("l1", 2, path, "", fixtureResumed, fixtureSecond)
	a, b := e.harvested(first), e.harvested(second)
	if a.Status != store.UsageOK || a.OutputTokens != 35 || a.CostEstUSD != 0.25 || a.Model != "claude-opus-5-6" ||
		a.Effort != "high" || a.Compactions != 0 {
		t.Errorf("first run: %+v", a)
	}
	if b.Status != store.UsageOK || b.OutputTokens != 70 || b.CostEstUSD != 0.5 || b.Compactions != 1 ||
		len(b.ModelChanges) != 1 || b.ModelChanges[0] != "claude-opus-5-5 -> claude-opus-5-6 (observed)" {
		t.Errorf("second run: %+v", b)
	}
	whole := transcript.ReadUsage(context.Background(), path, transcript.Claude, 0, fixtureSecond)
	if a.InputTokens+b.InputTokens != whole.InputTokens || a.OutputTokens+b.OutputTokens != whole.OutputTokens ||
		a.CacheReadTokens+b.CacheReadTokens != whole.CacheReadTokens ||
		a.CacheWriteTokens+b.CacheWriteTokens != whole.CacheWriteTokens || a.CostEstUSD+b.CostEstUSD != whole.CostUSD {
		t.Errorf("the runs add up to more or less than the file: %+v + %+v != %+v", a, b, whole)
	}
	e.tickOnce()
	if again, err := store.GetRunUsage(e.sv.S.DB, first); err != nil || !reflect.DeepEqual(again, a) {
		t.Errorf("read again: %+v %v", again, err)
	}
}

// A run that resumes a session whose earlier run was launched before
// transcripts were recorded counts only its own window, and the earlier
// run's model change raises nothing.
func TestHarvestResumedFromUnrecorded(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	path := fixture(t, dir, "claude-usage.jsonl", "s.jsonl")
	e.doneLane("l1")
	for i, r := range []*store.Run{
		{StartedAt: fixtureStart, Model: "claude-opus-5-6"},
		{StartedAt: fixtureResumed, Model: "claude-opus-5-6", Transcript: path},
	} {
		r.LaneID, r.Incarnation, r.Token, r.Adapter = "l1", i+1, randHex(8), e.sv.cfg.Adapter.Name()
		r.Phase, r.HarnessSessionID = store.PhaseExited, "s"
		if err := store.InsertRun(e.sv.S.DB, r); err != nil {
			t.Fatal(err)
		}
		r.EndedAt = []int64{fixtureFirst, fixtureSecond}[i]
		if err := store.SaveRun(e.sv.S.DB, r); err != nil {
			t.Fatal(err)
		}
	}
	u := e.harvested(2)
	if u.OutputTokens != 70 || u.CostEstUSD != 0.5 {
		t.Errorf("resumed run counted %d output tokens and $%v, want 70 and $0.5", u.OutputTokens, u.CostEstUSD)
	}
	// The resumed run's own change, 5-5 to 5-6, is its only one.
	if len(u.ModelChanges) != 1 || u.ModelChanges[0] != "claude-opus-5-5 -> claude-opus-5-6 (observed)" {
		t.Errorf("model changes %q", u.ModelChanges)
	}
	rows, err := store.AuditSince(e.sv.S.DB, 0, AuditModelMismatch)
	if err != nil {
		t.Fatal(err)
	}
	// Only the resumed run's own change: none from the earlier run's window.
	if len(rows) != 1 || rows[0].RunID != 2 ||
		rows[0].Detail != "the model changed: claude-opus-5-5 -> claude-opus-5-6 (observed)" {
		t.Errorf("mismatch rows %+v", rows)
	}
}

// A file that's gone, cut off or not JSON gives a missing or partial row,
// and the tick goes on.
func TestHarvestBadFiles(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	e.doneLane("l1")
	cut := filepath.Join(dir, "cut.jsonl")
	if err := os.WriteFile(cut, []byte(`{"type":"assistant","timestamp":"2026-12-29T10:00:02Z","message":{"id":"m","usage":{"output_tokens":3}}}`+"\n"+`{"type":"assist`), 0o600); err != nil {
		t.Fatal(err)
	}
	junk := filepath.Join(dir, "junk.jsonl")
	if err := os.WriteFile(junk, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct{ path, status, detail string }{
		{filepath.Join(dir, "gone.jsonl"), store.UsageMissing, "no such file"},
		{cut, store.UsagePartial, "no newline"},
		{junk, store.UsagePartial, "1 lines weren't JSON"},
	} {
		id := e.endedRun("l1", i+1, c.path, "", fixtureStart, fixtureFirst)
		if u := e.harvested(id); u.Status != c.status || !strings.Contains(u.Detail, c.detail) {
			t.Errorf("%s: %+v", c.path, u)
		}
	}
}

// A slow read runs off the tick: while it blocks, the tick still launches
// a lane queued meanwhile.
func TestHarvestBlockingReader(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	e, dir := newTranscriptEnv(t, func(c *Config) {
		c.ReadUsage = func(ctx context.Context, path string, f transcript.Format, from, to int64) *transcript.Usage {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return &transcript.Usage{Status: transcript.UsageOK, OutputTokens: 9}
		}
	})
	e.doneLane("l1")
	id := e.endedRun("l1", 1, filepath.Join(dir, "x.jsonl"), "", fixtureStart, fixtureFirst)
	e.tickOnce()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the read never started")
	}
	// tick waits for the submit's own work off the tick, not for the read.
	queued := e.submit("task")
	e.tick()
	if r := e.lane(queued).CurrentRunID; r == 0 {
		t.Fatal("the queued lane didn't launch while the read blocked")
	}
	if _, err := store.GetRunUsage(e.sv.S.DB, id); err == nil {
		t.Fatal("usage stored before the read ended")
	}
	close(release)
	if u := e.harvested(id); u.OutputTokens != 9 {
		t.Fatalf("got %+v", u)
	}
}

// A run asked for a full model ID that its transcript doesn't show, or
// whose model changed while it ran, gets one model_mismatch audit row and
// one attention item. Nothing stops it. An alias isn't compared.
func TestModelMismatch(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	// Each lane has a session of its own.
	file := map[string]string{}
	for _, id := range []string{"l1", "l2", "l3"} {
		e.doneLane(id)
		file[id] = fixture(t, dir, "claude-usage.jsonl", id+".jsonl")
	}
	// The first run shows claude-opus-5-6 with no change: a match, and an
	// alias.
	match := e.endedRun("l1", 1, file["l1"], "claude-opus-5-6[1m]", fixtureStart, fixtureFirst)
	alias := e.endedRun("l2", 1, file["l2"], "opus", fixtureStart, fixtureFirst)
	// Asked for sonnet's ID, and the resumed run changed model.
	other := e.endedRun("l3", 1, file["l3"], "claude-sonnet-5-6", fixtureStart, fixtureFirst)
	changed := e.endedRun("l3", 2, file["l3"], "opus", fixtureResumed, fixtureSecond)
	for _, id := range []int64{match, alias, other, changed} {
		e.harvested(id)
	}
	e.tickOnce()
	rows, err := store.AuditSince(e.sv.S.DB, 0, AuditModelMismatch)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].RunID != other || rows[1].RunID != changed {
		t.Fatalf("mismatch rows %+v, want runs %d and %d", rows, other, changed)
	}
	if a := rows[0]; a.Before != "" || a.After != "" ||
		a.Detail != "asked for claude-sonnet-5-6, the transcript shows claude-opus-5-6" {
		t.Errorf("row %+v", a)
	}
	if a := rows[1]; a.Detail != "the model changed: claude-opus-5-5 -> claude-opus-5-6 (observed)" {
		t.Errorf("row %+v", a)
	}
	items, _, err := AttentionIn(e.sv.S, e.clk.Now(), DefaultBusyStale, AnyWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	var got []AttentionItem
	for _, it := range items {
		if it.Kind == AttnModelMismatch {
			got = append(got, it)
		}
	}
	if len(got) != 2 || got[0].Lane.ID != "l3" || !got[0].Note().WorkerWords {
		t.Fatalf("mismatch items %+v", got)
	}
	var recorded int
	if err := e.sv.S.DB.QueryRow(`SELECT count(*) FROM attention WHERE kind = ?`, AttnModelMismatch).
		Scan(&recorded); err != nil || recorded != 2 {
		t.Fatalf("recorded %d attention rows: %v", recorded, err)
	}
	if l := e.lane("l3"); l.State != "done" {
		t.Errorf("lane l3 is %s", l.State)
	}
}

// The harvest stores the skills each run's window used, and reading a run
// again, even after its usage row is gone, adds no row.
func TestHarvestSkills(t *testing.T) {
	t.Parallel()
	e, dir := newTranscriptEnv(t, nil)
	path := fixture(t, dir, "claude-skills.jsonl", "s.jsonl")
	e.doneLane("l1")
	first := e.endedRun("l1", 1, path, "", fixtureStart, fixtureFirst)
	second := e.endedRun("l1", 2, path, "", fixtureResumed, fixtureSecond)
	e.harvested(first)
	e.harvested(second)
	skills := func(id int64) string {
		rows, err := store.RunSkills(e.sv.S.DB, id)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			ok := "-"
			if r.OK != nil {
				ok = map[bool]string{true: "1", false: "0"}[*r.OK]
			}
			out = append(out, fmt.Sprintf("%s/%d %s:%s %s ok=%s", r.Source, r.Seq, r.Plugin, r.Skill, r.How, ok))
		}
		return strings.Join(out, ", ")
	}
	want := "transcript/0 factory:implement invoked ok=1, transcript/1 factory:nope invoked ok=0, " +
		"transcript/2 :review-core read ok=1"
	if got := skills(first); got != want {
		t.Errorf("first run:\n got %s\nwant %s", got, want)
	}
	want2 := "transcript/0 :review-core read ok=1, transcript/1 :write-like-me invoked ok=-"
	if got := skills(second); got != want2 {
		t.Errorf("second run:\n got %s\nwant %s", got, want2)
	}
	if _, err := e.sv.S.DB.Exec(`DELETE FROM run_usage WHERE run_id = ?`, first); err != nil {
		t.Fatal(err)
	}
	e.harvested(first)
	r := e.run(first)
	if err := e.sv.saveUsage(r, transcript.ReadUsage(context.Background(), path, transcript.Claude, 0, fixtureFirst)); err != nil {
		t.Fatal(err)
	}
	if got := skills(first); got != want {
		t.Errorf("read again:\n got %s\nwant %s", got, want)
	}
}
