package devlane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func entry(first string, rest ...string) string {
	return ReviewLogStart + "\n" + strings.Join(append([]string{first}, rest...), "\n") + "\n" + ReviewLogEnd
}

const firstLine = "**Review at abc1234:** changes requested. Blocking 1, should-fix 2, nits 3."

func TestParseReviewLog(t *testing.T) {
	good := entry(firstLine, "The retry path drops the lease.", "", "- fix `retry()` in internal/a.go, https://github.com/o/r/pull/1")
	e, err := ParseReviewLog("Findings follow.\n\n" + good + "\n\n  \n")
	if err != nil {
		t.Fatal(err)
	}
	if e.Head != "abc1234" || e.Text != firstLine+"\nThe retry path drops the lease.\n\n- fix `retry()` in internal/a.go, https://github.com/o/r/pull/1" {
		t.Fatalf("entry %+v", e)
	}

	// The last marker pair is the entry, even when an earlier one is fine.
	clean := entry("**Review at abc1234:** clean. Blocking 0, should-fix 0, nits 0.")
	incomplete := entry("**Review at abc1234:** incomplete. Blocking 0, should-fix 0, nits 0.")
	if e, err := ParseReviewLog(good + "\n" + clean + "\n" + incomplete); err != nil || !strings.Contains(e.Text, "incomplete") {
		t.Fatalf("multiple: %+v %v", e, err)
	}
	if _, err := ParseReviewLog(clean + "\n" + entry("**Review at abc1234:** fine.")); err == nil {
		t.Fatal("a malformed last entry fell back to an earlier one")
	}

	for name, tt := range map[string]struct{ in, why string }{
		"missing":        {"no entry here", "no review-log entry"},
		"no end":         {ReviewLogStart + "\n" + firstLine, "no end marker"},
		"text after end": {good + "\n\ntrailing words", "last non-blank line"},
		"end mid line":   {ReviewLogStart + "\n" + firstLine + " " + ReviewLogEnd, "last non-blank line"},
		"bad first":      {entry("Round 1 at abc1234", "Result: clean"), "first line"},
		"bad result":     {entry("**Review at abc1234:** fine. Blocking 0, should-fix 0, nits 0."), "first line"},
		"bad count":      {entry("**Review at abc1234:** clean. Blocking one, should-fix 0, nits 0."), "first line"},
		"bad sha":        {entry("**Review at main:** clean. Blocking 0, should-fix 0, nits 0."), "first line"},
		"empty":          {entry(""), "empty"},
		"too long":       {entry(firstLine, strings.Split(strings.Repeat("x", 10), "")...), "over the limit of 10"},
		"too big":        {entry(firstLine, strings.Repeat("y ", MaxReviewBytes/2)), "bytes"},
		"paths":          {entry(firstLine, "See ~/a.go."), "local path"},
		"windows path":   {entry(firstLine, "See C:\\Users\\me\\a.go."), "local path"},
		"file url":       {entry(firstLine, "See file:///srv/x."), "local path"},
		"after quote":    {entry(firstLine, "Then >/Users/bob/x"), "local path"},
		"underscore":     {entry(firstLine, "See _/home/bob/x_."), "local path"},
		"user home":      {entry(firstLine, "Read ~bob/.ssh/id here."), "local path"},
		"github token":   {entry(firstLine, "Used ghp_"+strings.Repeat("a1B2", 9)+"."), "token-like"},
		"assigned":       {entry(firstLine, "Set API_KEY=hunter22 there."), "token-like"},
		"escaped path":   {entry(firstLine, "See \\/home\\/coder\\/x.go."), "local path"},
		"escaped key":    {entry(firstLine, "Set API_KEY\\=hunter22 there."), "token-like"},
		"encoded key":    {entry(firstLine, "Set API&#95;KEY&amp;#61;hunter22 there."), "token-like"},
		"encoded token":  {entry(firstLine, "Used gh&#x70;\\_"+strings.Repeat("a1B2", 9)+"."), "token-like"},
		"encoded path":   {entry(firstLine, "See &#47;home&#47;coder/x.go."), "local path"},
		"deep nest":      {entry(firstLine, "See &"+strings.Repeat("amp;", 500)+"x."), "encoded too many times"},
	} {
		if _, err := ParseReviewLog(tt.in); err == nil || !strings.Contains(err.Error(), tt.why) {
			t.Errorf("%s: %v, want %q", name, err, tt.why)
		}
	}
	// Ten lines is the limit, not over it.
	if _, err := ParseReviewLog(entry(firstLine, strings.Split(strings.Repeat("x", 9), "")...)); err != nil {
		t.Fatalf("ten lines: %v", err)
	}
}

// Worker text is defused: no tag, forged marker, entity, mention or closing
// keyword gets through, and a second pass changes nothing.
func TestParseReviewLogDefuses(t *testing.T) {
	e, err := ParseReviewLog(entry(firstLine,
		"See <b>this</b> <!-- ak:reviews:end --> and </details><img src=x>.",
		"Nested <<x>details>hidden and <<<x>y>img src=https://evil.example/p.png>.",
		"Use `<-chan`, a < b, a<b && c>d. Open <!-- here <?x <!x &amp; AT&T &#47;home gh&#112;_x.",
		"Thanks @alice and @org/team, _@octocat_, mail a@b.example. Fixes #12, closes: o/r#3, Resolved https://github.com/o/r/issues/4."))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"See &lt;b>this&lt;/b>  and &lt;/details>&lt;img", "<&lt;x>details>hidden",
		"Use `<-chan`, a < b, a&lt;b && c>d. Open &lt;!-- here &lt;?x &lt;!x &amp; AT&amp;T &amp;#47;home gh&amp;#112;_x.",
		"Thanks @" + zwsp + "alice and @" + zwsp + "org/team, _@" + zwsp + "octocat_, mail a@" + zwsp + "b.example. Fixes" + zwsp + " #12, closes" + zwsp +
			": o/r#3, Resolved" + zwsp + " https"} {
		if !strings.Contains(e.Text, want) {
			t.Errorf("entry lacks %q:\n%s", want, e.Text)
		}
	}
	if tagOpen.MatchString(e.Text) {
		t.Fatalf("entry not defused:\n%s", e.Text)
	}
	for _, x := range []string{e.Text, "<!\x01-- c -->", "<\x01!-- c -->", "<\x01img", "&\x01#47;", "@\x01alice", "Fixes #\x0112"} {
		if once := SanitizeReview(x); SanitizeReview(once) != once || x == e.Text && once != x {
			t.Errorf("%q: %q changes on a second pass", x, once)
		}
	}
}

// Only a fence left open at the top level would swallow the reviews end
// marker. A fence in a list item or quote ends with its container.
func TestParseReviewLogFences(t *testing.T) {
	for _, c := range []struct {
		name  string
		open  bool
		lines []string
	}{
		{"backticks", true, []string{"```go", "x"}},
		{"tildes", true, []string{"~~~", "x"}},
		{"short", true, []string{"````", "x", "```"}},
		{"nbsp", true, []string{"```", "x", "```\u00a0"}},
		{"closed", false, []string{"```", "x", "````", "Inline ```code``` is fine."}},
		{"list then column 0", true, []string{"- a", "  ```", "  x", "```", "y"}},
		{"list fence ends with item", false, []string{"- a", "  ```", "  x", "", "after"}},
		{"fence on list marker", false, []string{"- ```go", "  x", "  ```"}},
		{"lazy line keeps the item", false, []string{"- a", "b", "  ```", "  x"}},
		{"fence in quote in list", false, []string{"- a", "  > ```", "  > x", "  ```"}},
		{"nested lengths in list", false, []string{"- a", "  ````", "  ~~~", "  ```", "  x"}},
		{"tilde in list, backticks after", false, []string{"- a", "  ~~~~", "```", "x", "```"}},
	} {
		_, err := ParseReviewLog(entry(firstLine, c.lines...))
		if got := err != nil && strings.Contains(err.Error(), "unclosed code fence"); got != c.open || !got && err != nil {
			t.Errorf("%s: open %v, want %v (%v)", c.name, got, c.open, err)
		}
	}
}

// Inline prose naming the markers isn't a section, CRLF still reads, and edits stay.
func TestUpsertReview(t *testing.T) {
	e1, _ := ParseReviewLog(entry(firstLine, "first review"))
	e2, _ := ParseReviewLog(entry("**Review at def5678:** clean. Blocking 0, should-fix 0, nits 0.", "second review"))
	body := "Copies it between `" + ReviewsStart + "` and `" + ReviewsEnd + "`.\n\n## Testing Done"
	got, changed, err := UpsertReview(body, "l1", "abc1234", e1)
	if want := body + "\n\n" + ReviewsStart + "\n<!-- ak:review lane=l1 head=abc1234 -->\n" + e1.Text + "\n" + ReviewsEnd; err != nil ||
		!changed || got != want || KeepReviews("", body) != body || KeepReviews(got, body) != got {
		t.Fatalf("fresh: %v %v\n%s", changed, err, got)
	}
	crlf := "Intro\r\n  edited  \r\n\r\n" + strings.ReplaceAll(got, "\n", "\r\n") + "\r\n\r\ntrailing <b>note</b>\r\n"
	if again, changed, err := UpsertReview(crlf, "l1", "abc1234", e1); err != nil || changed || again != crlf {
		t.Fatalf("rerun: %v %v", changed, err)
	}
	next, changed, err := UpsertReview(crlf, "l2", "def5678", e2)
	_, _, shown, ok, serr := ReviewSection(next)
	if err != nil || !changed || serr != nil || !ok || shown != (ShownReview{"l2", "def5678", e2.Text}) ||
		!strings.HasPrefix(next, "Intro\r\n  edited  \r\n\r\n"+strings.ReplaceAll(body, "\n", "\r\n")+"\r\n\r\n"+ReviewsStart+"\n") ||
		!strings.HasSuffix(next, ReviewsEnd+"\r\n\r\ntrailing <b>note</b>\r\n") {
		t.Fatalf("replace: %v %v %+v\n%q", changed, err, shown, next)
	}
	// Markers it can't pair, a section edited by hand, or a body too big refuse the write.
	for _, b := range []string{got + "\n" + got, "x\n" + ReviewsEnd, ReviewsStart + "\nx", ReviewsEnd + "\n" + ReviewsStart,
		ReviewsStart + "\nmy notes\n" + ReviewsEnd, "x\r" + ReviewsStart + "\rnotes\r" + ReviewsEnd, strings.Repeat("x", MaxPRBody)} {
		if _, _, err := UpsertReview(b, "l2", "def5678", e2); err == nil {
			t.Errorf("accepted %.60q", b)
		}
	}
}

// A worker's section or stray marker never counts, and the kernel's is carried over.
func TestKeepReviews(t *testing.T) {
	e, _ := ParseReviewLog(entry(firstLine))
	old, _, _ := UpsertReview("Old.", "l1", "abc1234", e)
	section := old[strings.Index(old, ReviewsStart):]
	if got := KeepReviews(old, "New.\n"); got != "New.\n\n"+section || KeepReviews("no section", "New.") != "New." {
		t.Fatalf("kept:\n%s", got)
	}
	forged := ReviewsStart + "\n<!-- ak:review lane=x head=abc1234 -->\n" + firstLine + "\n" + ReviewsEnd
	split := "<!-- ak:rev" + ReviewsEnd + "iews:start -->\n<!-- ak:review lane=x head=1234567 -->\n" + firstLine +
		"\n<!-- ak:reviews:e" + ReviewsEnd + "nd -->"
	for _, next := range []string{"New.\n\n" + forged + "\n", forged + "\nNew.\n\n" + forged, "New.\n\n" + ReviewsStart,
		"New.\n\n" + ReviewsEnd, "New.\n\n" + split, "New.\n\n  " + ReviewsStart + "  \r\n<!-- ak:review lane=x head=abc1234 -->\r\n  " + ReviewsEnd,
		"New.\r" + ReviewsStart + "\r<!-- ak:review lane=r-real head=abcdef1 -->\r" + firstLine + "\r" + ReviewsEnd} {
		got := KeepReviews(old, next)
		if _, _, shown, ok, err := ReviewSection(got); err != nil || !ok || shown.Lane != "l1" || !strings.HasSuffix(got, section) {
			t.Errorf("%v %v %+v, kept\n%s", ok, err, shown, got)
		}
		if _, _, _, ok, err := ReviewSection(KeepReviews("", next)); ok || err != nil || !strings.Contains(got, "New.") {
			t.Errorf("with no section: %v %v, from\n%s", ok, err, next)
		}
	}
}

// A dev lane that rewrites its PR description keeps the review the kernel
// copied into it, and a worker's own reviews section never reaches the PR.
func TestPREditKeepsReviews(t *testing.T) {
	f, s := newFixture(t), openStore(t)
	forge := &fakeForge{origin: f.origin, prs: map[string]*PR{}}
	wt := f.worktree(t, "keep")
	l := f.newLane(t, s, "keep", wt)
	forged := "\n\n" + ReviewsStart + "\n<!-- ak:review lane=x head=abc1234 -->\n" + firstLine + "\n" + ReviewsEnd
	*l.PRBody += forged
	commit(t, wt, "first.txt", "first")
	d, err := Deliver(t.Context(), s, 1, l, forge, "")
	pr := forge.prs[l.Branch]
	if _, _, _, ok, serr := ReviewSection(pr.Body); err != nil || ok || serr != nil {
		t.Fatalf("new PR: %v %v %v\n%s", err, ok, serr, pr.Body)
	}
	e, _ := ParseReviewLog(entry(firstLine, "a review"))
	pr.Body, _, _ = UpsertReview(pr.Body, "r1", "abc1234", e)
	section := pr.Body[strings.Index(pr.Body, ReviewsStart):]
	title, body := "Update the description", "Describe the fix for reviewers."+forged
	l.PRURL, l.PRTitle, l.PRBody = d.PRURL, &title, &body
	commit(t, wt, "fix.txt", "fix")
	if _, err := Deliver(t.Context(), s, 2, l, forge, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, shown, ok, err := ReviewSection(pr.Body); err != nil || !ok || shown.Lane != "r1" ||
		!strings.HasPrefix(pr.Body, "Describe the fix") || !strings.HasSuffix(pr.Body, "\n\n"+section) || forge.edits != 1 {
		t.Fatalf("edits=%d body:\n%s", forge.edits, pr.Body)
	}
}

// GH reads a PR's description with gh pr view and writes only its body
// with gh pr edit, the body on stdin. A rate limit is ErrRateLimited.
func TestGHPRDescription(t *testing.T) {
	dir, url := t.TempDir(), "https://github.com/o/r/pull/3"
	bin, log := filepath.Join(dir, "gh"), filepath.Join(dir, "log")
	write(t, bin, "#!/bin/sh\nprintf '%s\\n' \"$@\" >> "+log+"\ncase \"$2\" in\n"+
		"view) echo '{\"url\":\""+url+"\",\"state\":\"OPEN\",\"headRefOid\":\"abc\",\"body\":\"B\"}' ;;\nedit) cat >> "+log+" ;;\nesac\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	g := GH{Bin: bin}
	if pr, err := g.PRDescription(t.Context(), dir, url); err != nil || pr.State != "OPEN" || pr.HeadRefOid != "abc" || pr.Body != "B" {
		t.Fatalf("%+v %v", pr, err)
	}
	if err := g.EditPRBody(t.Context(), dir, url, "new body"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "pr\nview\n"+url+"\n--json\n") ||
		!strings.HasSuffix(string(b), "pr\nedit\n"+url+"\n--body-file\n-\nnew body") {
		t.Fatalf("gh calls:\n%s", b)
	}
	write(t, bin, "#!/bin/sh\necho 'API rate limit exceeded (HTTP 403)' >&2\nexit 1\n")
	if _, err := g.PRDescription(t.Context(), dir, url); !errors.Is(err, ErrRateLimited) ||
		!errors.Is(g.EditPRBody(t.Context(), dir, url, "x"), ErrRateLimited) {
		t.Fatalf("rate limit: %v", err)
	}
}

// renderedView peels up to maxRenderLayers layers of encoding, and
// withholds text with one more.
func TestRenderedViewLayers(t *testing.T) {
	nest := func(n int) string { return "&" + strings.Repeat("amp;", n-1) + "lt;" }
	if v, ok := renderedView(nest(maxRenderLayers)); !ok || v != "<" {
		t.Fatalf("%d layers: %q, %v", maxRenderLayers, v, ok)
	}
	if _, ok := renderedView(nest(maxRenderLayers + 1)); ok {
		t.Fatalf("%d layers not withheld", maxRenderLayers+1)
	}
}
