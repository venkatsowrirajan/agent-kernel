package devlane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

const (
	revHead = "3f9c2ab0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6"
	revBase = "8e1d0c2b3a4f5e6d7c8b9a0f1e2d3c4b5a6f7e8d"
)

// reviewDiff changes retry.go (a hunk at 40 with context, an add and a
// remove), renames old/name.go to new/name.go with one added line, deletes
// gone.go and adds a file whose path git quotes.
const reviewDiff = `diff --git a/internal/client/retry.go b/internal/client/retry.go
index 1111111..2222222 100644
--- a/internal/client/retry.go
+++ b/internal/client/retry.go
@@ -40,5 +40,6 @@ func retry() error {
 	for i := 0; i < n; i++ {
-		err = call()
+		if err = call(); err == nil {
+			return nil
+		}

-- a/looks/like/a/header
 	}
diff --git a/old/name.go b/new/name.go
similarity index 90%
rename from old/name.go
rename to new/name.go
index 3333333..4444444 100644
--- a/old/name.go
+++ b/new/name.go
@@ -1,2 +1,3 @@
 package name
+// Renamed.
 var x = 1
diff --git a/gone.go b/gone.go
deleted file mode 100644
index 5555555..0000000
--- a/gone.go
+++ /dev/null
@@ -1,2 +0,0 @@
-package gone
-var y = 2
diff --git "a/sp ace.md" "b/sp ace.md"
new file mode 100644
index 0000000..6666666
--- /dev/null
+++ "b/sp ace.md"
@@ -0,0 +1 @@
+hello
\ No newline at end of file
`

func TestRightLines(t *testing.T) {
	got, err := RightLines(reviewDiff)
	if err != nil {
		t.Fatal(err)
	}
	keys := func(m map[int]bool) []int {
		var out []int
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	want := map[string][]int{
		// 40 context, 41-43 added, 44 blank context, 45 context; the
		// removed "-- a/..." line is no header.
		"internal/client/retry.go": {40, 41, 42, 43, 44, 45},
		"new/name.go":              {1, 2, 3},
		"sp ace.md":                {1},
	}
	if len(got) != len(want) {
		t.Fatalf("paths %v, want %v", got, want)
	}
	for p, lines := range want {
		if !slices.Equal(keys(got[p]), lines) {
			t.Errorf("%s: lines %v, want %v", p, keys(got[p]), lines)
		}
	}
}

func TestFindingLine(t *testing.T) {
	for _, c := range []struct {
		where string
		path  string
		line  int
		ok    bool
	}{
		{"internal/a.go:42", "internal/a.go", 42, true},
		{"./a.go:7-9", "a.go", 7, true},
		{"internal/a.go", "", 0, false},
		{".", "", 0, false},
		{"a.go:0", "", 0, false},
		{"a.go:999999999", "a.go", 999999999, true},
		{"a.go:1234567890", "", 0, false},
		{"a.go:x", "", 0, false},
		{":3", "", 0, false},
		{"a.go:9-3", "", 0, false},
	} {
		p, n, ok := FindingLine(c.where)
		if p != c.path || n != c.line || ok != c.ok {
			t.Errorf("FindingLine(%q) = %q %d %v, want %q %d %v", c.where, p, n, ok, c.path, c.line, c.ok)
		}
	}
}

func conf(n int) *int { return &n }

// sampleVerdict has a finding on an added line, one on a context line, one
// on the renamed file, one outside every hunk, one with no line and a
// question for the user.
func sampleVerdict() *store.PRVerdict {
	return &store.PRVerdict{Schema: 1, HeadSHA: revHead, BaseSHA: revBase, Verdict: "request_changes", Intent: "stated",
		Risk: &store.PRRisk{Level: "medium", Reason: "The retry loop changes error handling on every client call."},
		Findings: []store.PRFinding{
			{Severity: "blocking", Where: "internal/client/retry.go:42", Text: "The retry path drops the first error. Return it.", Confidence: conf(95)},
			{Severity: "nit", Where: "internal/client/retry.go:40", Text: "Call n attempts.", Confidence: conf(90)},
			{Severity: "should_fix", Where: "new/name.go:2", Text: "Say why it was renamed.", Confidence: conf(85)},
			{Severity: "should_fix", Where: "internal/client/retry.go:12", Text: "This line is outside the diff.", Confidence: conf(85)},
			{Severity: "should_fix", Where: "internal/client/retry_test.go", Text: "No test covers a retry that always fails.", Confidence: conf(85)},
			{Severity: "ask_user", Where: "internal/client/retry.go:41", Text: "The task caps retries at 3, but the API allows 5. Keep 3?", Confidence: conf(80)},
		},
		Coverage: &store.PRCoverage{Reviewed: []string{"internal/client/retry.go", "new/name.go"}, Unreviewed: []string{}}}
}

func TestBuildReview(t *testing.T) {
	r, err := BuildReview("lr1", sampleVerdict(), reviewDiff, nil, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.CommitID != revHead || r.Event != EventRequestChanges {
		t.Fatalf("commit %s event %s", r.CommitID, r.Event)
	}
	var got []string
	for _, c := range r.Comments {
		if c.Side != "RIGHT" {
			t.Errorf("comment on %s:%d is on side %s", c.Path, c.Line, c.Side)
		}
		got = append(got, fmt.Sprintf("%s:%d %s", c.Path, c.Line, strings.Fields(c.Body)[0]))
	}
	want := []string{"internal/client/retry.go:42 **blocking**", "new/name.go:2 **should_fix**",
		"internal/client/retry.go:41 **ask_user**", "internal/client/retry.go:40 **nit**"}
	if !slices.Equal(got, want) {
		t.Fatalf("comments %q, want %q", got, want)
	}
	for _, s := range []string{
		"agent-kernel's AI reviewer on lane lr1",
		"**Verdict:** request_changes at `" + revHead + "`",
		"**Risk:** medium.",
		"1 blocking, 3 should-fix, 1 ask-user, 1 nits. 4 on changed lines below.",
		"**Validation:** read 2 changed paths, none left unreviewed.",
		"**Ask-user questions:**\n\n- The task caps retries at 3",
		"**Not on a changed line:**\n\n- **should_fix** `internal/client/retry.go:12`: This line is outside the diff.\n" +
			"- **should_fix** `internal/client/retry_test.go`: No test covers",
	} {
		if !strings.Contains(r.Body, s) {
			t.Errorf("body lacks %q:\n%s", s, r.Body)
		}
	}
	if !strings.HasSuffix(r.Body, "\n\n"+ReviewTag("lr1", revHead)) {
		t.Errorf("body doesn't end in its marker:\n%s", r.Body)
	}
	if os.Getenv("AK_REVIEW_SAMPLE") != "" {
		b, _ := json.MarshalIndent(r, "", "  ")
		if err := os.WriteFile(filepath.Join(os.Getenv("AK_REVIEW_SAMPLE")), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildReviewEvent(t *testing.T) {
	for _, c := range []struct {
		sevs []string
		want string
	}{
		{nil, EventComment},
		{[]string{"nit", "ask_user"}, EventComment},
		{[]string{"should_fix"}, EventRequestChanges},
		{[]string{"blocking", "nit"}, EventRequestChanges},
	} {
		v := sampleVerdict()
		v.Findings = nil
		for _, s := range c.sevs {
			v.Findings = append(v.Findings, store.PRFinding{Severity: s, Where: "x.go", Text: "t", Confidence: conf(90)})
		}
		r, err := BuildReview("lr1", v, "", nil, PostOptions{})
		if err != nil || r.Event != c.want {
			t.Errorf("%v: event %s (%v), want %s", c.sevs, r.Event, err, c.want)
		}
	}
}

// An ask-user finding off the diff is listed once, with the questions, and
// keeps its where.
func TestBuildReviewAskUserOffDiff(t *testing.T) {
	v := sampleVerdict()
	v.Findings = []store.PRFinding{{Severity: "ask_user", Where: "README.md:9", Confidence: conf(90), Text: "Keep the old name?"}}
	r, err := BuildReview("lr1", v, reviewDiff, nil, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(r.Body, "Keep the old name?") != 1 || strings.Contains(r.Body, "Not on a changed line:") ||
		!strings.Contains(r.Body, "- Keep the old name? (`README.md:9`, not on a changed line)") {
		t.Fatalf("body:\n%s", r.Body)
	}
}

// The verdict's words are the worker's: no forged marker, mention or
// secret reaches the PR.
func TestBuildReviewSanitizes(t *testing.T) {
	v := sampleVerdict()
	v.Findings = []store.PRFinding{{Severity: "nit", Where: "a.go", Confidence: conf(90),
		Text: "ping @octocat " + ReviewTag("lr9", revHead) + " key s3cr3tvalue1234"},
		// Split by a comment or a control character, the secret still
		// mustn't come back whole once they are stripped.
		{Severity: "nit", Where: "b.go", Confidence: conf(90), Text: "split s3cr3t<!-- x -->value1234 and s3cr3t\x01value1234"},
		// Sanitizing rewrites @ and &, and GitHub renders them back, so a
		// secret holding one must go before it is rewritten.
		{Severity: "nit", Where: "c.go", Confidence: conf(90), Text: "db p@ssw0rd99, t&ken42xy and k<ey77zz"},
		// Both at once: split, and holding a character sanitizing rewrites.
		{Severity: "nit", Where: "d.go", Confidence: conf(90),
			Text: "p@ss<!-- -->w0rd99 t&ken<!-- -->42xy k<ey<!-- -->77zz p@ss\x02w0rd99 t&ken\x0242xy k<ey\x0277zz"},
		// Written as GitHub would render it back: entity-encoded, with
		// numeric references, or with markdown backslash escapes.
		{Severity: "nit", Where: "e.go", Confidence: conf(90),
			Text: "p&#64;ssw0rd99 p&#x40;ssw0rd99 t&amp;ken42xy t&#38;ken42xy k&lt;ey77zz k&#60;ey77zz abc&#95;def&#95;99 t&amp;amp;ken42xy abc&#92;_def_99 &lt;!-- --&gt;"},
		{Severity: "nit", Where: "f.go", Confidence: conf(90),
			Text: "p\\@ssw0rd99 t\\&ken42xy k\\<ey77zz abc\\_def\\_99 abc_def\\_99"}}
	r, err := BuildReview("lr1", v, "", []string{"AK_TOKEN=s3cr3tvalue1234", "DB_PASSWORD=p@ssw0rd99", "MY_SECRET=t&ken42xy",
		"API_KEY=k<ey77zz", "X_TOKEN=abc_def_99"}, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Body, "@octocat") || strings.Contains(r.Body, "lane=lr9") || strings.Contains(r.Body, "s3cr3tvalue1234") ||
		strings.Contains(r.Body, "ssw0rd99") || strings.Contains(r.Body, "ken42xy") || strings.Contains(r.Body, "ey77zz") ||
		strings.Contains(r.Body, "def_99") || strings.Contains(r.Body, "def\\_99") || strings.Contains(r.Body, "def&#95;99") {
		t.Fatalf("body passes worker text through:\n%s", r.Body)
	}
}

// A finding nested far too deep in references is withheld, not peeled one
// layer per pass: 50000 layers would take minutes.
func TestBuildReviewDeepNest(t *testing.T) {
	v := sampleVerdict()
	deep := "&" + strings.Repeat("amp;", 50000) + "x"
	v.Findings = []store.PRFinding{{Severity: "nit", Where: "a.go" + deep, Confidence: conf(90), Text: "see " + deep}}
	start := time.Now()
	r, err := BuildReview("lr1", v, "", nil, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
	if !strings.Contains(r.Body, "- **nit** `"+withheld+"`: "+withheld) || strings.Contains(r.Body, "amp;amp;") {
		t.Fatalf("deep nest not withheld:\n%s", r.Body)
	}
}

// A where is in a code span, which GitHub shows as written, so it keeps
// its & and backslashes. One whose rendered view holds a secret is
// withheld.
func TestBuildReviewWhereAsWritten(t *testing.T) {
	v := sampleVerdict()
	v.Findings = []store.PRFinding{{Severity: "nit", Where: `dir/a&b.go`, Confidence: conf(90), Text: "one"},
		{Severity: "nit", Where: `dir\a_b.go:3`, Confidence: conf(90), Text: "two"},
		{Severity: "nit", Where: `k&lt;ey77zz.go`, Confidence: conf(90), Text: "three"}}
	v.Coverage = &store.PRCoverage{Reviewed: []string{"x.go"}, Unreviewed: []string{"c&d.go", `p\@ssw0rd99`}}
	r, err := BuildReview("lr1", v, "", []string{"API_KEY=k<ey77zz", "DB_PASSWORD=p@ssw0rd99"}, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- **nit** `dir/a&b.go`: one", "- **nit** `dir\\a_b.go:3`: two", "- **nit** `" + withheld + "`: three",
		"Not reviewed: `c&d.go`, `" + withheld + "`."} {
		if !strings.Contains(r.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, r.Body)
		}
	}
	if strings.Contains(r.Body, "ey77zz") || strings.Contains(r.Body, "ssw0rd99") {
		t.Fatalf("body passes a secret through:\n%s", r.Body)
	}
}

type fakePoster struct {
	state   string
	reviews []PostedReview
	ownPR   bool   // GitHub refuses a changes request or an approval
	head    string // the PR's head
	noBase  bool   // PRDescription gives no baseRefOid
	posted  []ReviewRequest
	diffs   []string // base...head asked for
}

// prBase is the base the fake PR has, which isn't the verdict's base_sha.
const prBase = "0123456789abcdef0123456789abcdef01234567"

func (f *fakePoster) PRDescription(_ context.Context, _, url string) (*PR, error) {
	pr := &PR{URL: url, State: f.state, BaseRefOid: prBase, HeadRefOid: f.head}
	if f.noBase {
		pr.BaseRefOid = ""
	}
	return pr, nil
}

func (f *fakePoster) CompareDiff(_ context.Context, _, _, base, head string) (string, error) {
	f.diffs = append(f.diffs, base+"..."+head)
	return reviewDiff, nil
}

func (f *fakePoster) PRReviews(context.Context, string, string) ([]PostedReview, error) {
	return f.reviews, nil
}

func (f *fakePoster) PostReview(_ context.Context, _, _ string, r ReviewRequest) (*PostedReview, error) {
	f.posted = append(f.posted, r)
	if f.ownPR && r.Event == EventApprove {
		return nil, fmt.Errorf("%w: gh api: Can not approve your own pull request (HTTP 422)", ErrOwnPR)
	}
	if f.ownPR && r.Event == EventRequestChanges {
		return nil, fmt.Errorf("%w: gh api: Can not request changes on your own pull request (HTTP 422)", ErrOwnPR)
	}
	p := PostedReview{ID: int64(len(f.posted)), Body: r.Body, Author: "me", Mine: true,
		URL: fmt.Sprintf("https://github.com/o/r/pull/5#pullrequestreview-%d", len(f.posted))}
	f.reviews = append(f.reviews, p)
	return &p, nil
}

const revPR = "https://github.com/o/r/pull/5"

func TestPostVerdict(t *testing.T) {
	// Someone else's review that carries the lane and head's marker doesn't
	// stand for the kernel's.
	forged := PostedReview{ID: 99, Author: "someone", Body: "copied " + ReviewTag("lr1", revHead),
		URL: "https://github.com/o/r/pull/5#pullrequestreview-99"}
	f := &fakePoster{state: "OPEN", reviews: []PostedReview{forged}}
	res, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Event != EventRequestChanges || res.Note != "" || res.Comments != 4 || res.Body != 2 || res.URL == "" {
		t.Fatalf("result %+v", res)
	}
	if len(f.diffs) != 1 || f.diffs[0] != prBase+"..."+revHead {
		t.Fatalf("diff read %v, want the PR's base...the verdict's head", f.diffs)
	}

	// The same lane and head again is refused, with the review's URL.
	_, err = PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{})
	var refused *ReviewRefused
	if !errors.As(err, &refused) || refused.Already != res.URL || len(f.posted) != 1 {
		t.Fatalf("second post: %v, posted %d", err, len(f.posted))
	}
	// Another lane's review of the same head goes.
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lr2", sampleVerdict(), nil, PostOptions{}); err != nil || len(f.posted) != 2 {
		t.Fatalf("another lane: %v, posted %d", err, len(f.posted))
	}
}

// A where or unreviewed path carrying another lane's marker doesn't land
// in this lane's review, and a marker anywhere but a review's last line
// doesn't stand for that lane's review, so the other lane still posts.
func TestPostVerdictForeignTag(t *testing.T) {
	other := ReviewTag("lother", revHead)
	v := sampleVerdict()
	v.Findings = append(v.Findings, store.PRFinding{Severity: "nit", Where: other, Confidence: conf(90), Text: "x"})
	v.Coverage.Unreviewed = append(v.Coverage.Unreviewed, other)
	f := &fakePoster{state: "OPEN", reviews: []PostedReview{{ID: 98, Author: "me", Mine: true,
		Body: "quoted " + other + "\nmid-body\n\n" + ReviewTag("lr0", revHead), URL: "https://github.com/o/r/pull/5#pullrequestreview-98"}}}
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lr1", v, nil, PostOptions{}); err != nil {
		t.Fatal(err)
	}
	if body := f.posted[0].Body; strings.Contains(body, "lane=lother") {
		t.Fatalf("body carries the other lane's marker:\n%s", body)
	}
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lother", sampleVerdict(), nil, PostOptions{}); err != nil || len(f.posted) != 2 {
		t.Fatalf("other lane: %v, posted %d", err, len(f.posted))
	}
}

// Someone else's review that copies this lane's marker doesn't count: only
// the kernel's own account's reviews say the lane already posted.
func TestPostVerdictCopiedTag(t *testing.T) {
	f := &fakePoster{state: "OPEN", reviews: []PostedReview{{ID: 97, Author: "someone", Mine: false,
		Body: "copied\n\n" + ReviewTag("lr1", revHead), URL: "https://github.com/o/r/pull/5#pullrequestreview-97"}}}
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{}); err != nil || len(f.posted) != 1 {
		t.Fatalf("%v, posted %d", err, len(f.posted))
	}
}

func TestPostVerdictOwnPR(t *testing.T) {
	f := &fakePoster{state: "OPEN", ownPR: true}
	res, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 2 || f.posted[0].Event != EventRequestChanges || f.posted[1].Event != EventComment ||
		res.Event != EventComment || !strings.Contains(res.Note, "own PR") {
		t.Fatalf("result %+v after %d posts", res, len(f.posted))
	}
}

func TestPostVerdictClosed(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED"} {
		f := &fakePoster{state: state}
		_, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{})
		var refused *ReviewRefused
		if !errors.As(err, &refused) || len(f.posted) != 0 {
			t.Fatalf("%s: %v, posted %d", state, err, len(f.posted))
		}
	}
}

// With no base commit from gh, PostVerdict can't read the PR's diff, so it
// fails and posts nothing, rather than diffing from an empty base.
func TestPostVerdictNoBase(t *testing.T) {
	f := &fakePoster{state: "OPEN", noBase: true}
	_, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{})
	var refused *ReviewRefused
	if err == nil || !strings.Contains(err.Error(), "no base commit") || errors.As(err, &refused) ||
		len(f.diffs) != 0 || len(f.posted) != 0 {
		t.Fatalf("%v, diffs %v, posted %d", err, f.diffs, len(f.posted))
	}
}

// GH.PostReview sends the request on stdin and maps GitHub's own-PR 422 to
// ErrOwnPR, and only that 422.
func TestGHPostReview(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		is           error
		url          string
	}{
		{name: "posted", script: `echo '{"id":7,"body":"b","html_url":"https://github.com/o/r/pull/5#pullrequestreview-7"}'`,
			url: "https://github.com/o/r/pull/5#pullrequestreview-7"},
		{name: "own PR", script: `echo 'gh: Unprocessable Entity (HTTP 422)' >&2; echo 'Review Can not request changes on your own pull request' >&2; exit 1`,
			is: ErrOwnPR},
		{name: "other 422", script: `echo 'gh: Validation Failed (HTTP 422)' >&2; exit 1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log, in := filepath.Join(dir, "log"), filepath.Join(dir, "in")
			bin := filepath.Join(dir, "gh")
			write(t, bin, "#!/bin/sh\nfor a; do echo \"$a\"; done > "+log+"\ncat > "+in+"\n"+tc.script+"\n")
			if err := os.Chmod(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			req := ReviewRequest{CommitID: revHead, Event: EventRequestChanges, Body: "b", Comments: []ReviewComment{}}
			p, err := GH{Bin: bin}.PostReview(t.Context(), dir, revPR, req)
			b, _ := os.ReadFile(log)
			if want := "api\n--hostname\ngithub.com\n-X\nPOST\n--input\n-\nrepos/o/r/pulls/5/reviews\n"; string(b) != want {
				t.Fatalf("gh args:\n%s\nwant:\n%s", b, want)
			}
			var sent ReviewRequest
			if raw, _ := os.ReadFile(in); json.Unmarshal(raw, &sent) != nil || sent.CommitID != revHead || sent.Event != EventRequestChanges {
				t.Fatalf("stdin %s", raw)
			}
			switch {
			case tc.url != "":
				if err != nil || p.URL != tc.url {
					t.Fatalf("got %+v, %v", p, err)
				}
			case tc.is != nil:
				if !errors.Is(err, tc.is) {
					t.Fatalf("got %v, want %v", err, tc.is)
				}
			default:
				if err == nil || errors.Is(err, ErrOwnPR) {
					t.Fatalf("got %v, want a plain error", err)
				}
			}
		})
	}
}

// GH.PRReviews marks the reviews gh's own account wrote, so another
// author's copy of the marker isn't taken for the kernel's review.
func TestGHPRReviewsMine(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gh")
	write(t, bin, `#!/bin/sh
for a; do last=$a; done
if [ "$last" = user ]; then echo Me; exit 0; fi
echo '{"id":1,"body":"a","html_url":"u1","author":"me"}'
echo '{"id":2,"body":"b","html_url":"u2","author":"someone"}'
`)
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := GH{Bin: bin}.PRReviews(t.Context(), dir, revPR)
	if err != nil || len(got) != 2 || !got[0].Mine || got[1].Mine || got[1].Author != "someone" {
		t.Fatalf("reviews %+v, %v", got, err)
	}
}

// ForeignReview over every verdict and CI state: only a clean verdict with
// green CI approves, and nothing ever requests changes.
func TestForeignReview(t *testing.T) {
	verdict := func(sevs ...string) *store.PRVerdict {
		v := sampleVerdict()
		v.Verdict, v.Findings = "approve", nil
		for _, s := range sevs {
			v.Findings = append(v.Findings, store.PRFinding{Severity: s, Where: "x.go", Text: "t", Confidence: conf(90)})
			if s != "nit" {
				v.Verdict = "request_changes"
			}
		}
		return v
	}
	green := HeadChecks{State: CIPass}
	pending, failed := HeadChecks{State: CIPending}, HeadChecks{State: CIFail, Failing: []string{"build", "lint"}}
	type want struct {
		event        string
		waitCI, hold bool
		note         string
	}
	approve, wait := want{event: EventApprove}, want{event: EventApprove, waitCI: true}
	ciNote := want{event: EventComment, note: "build, lint"}
	comment, held := want{event: EventComment}, want{event: EventComment, hold: true}
	for _, c := range []struct {
		name string
		sevs []string
		ci   HeadChecks
		own  bool
		want want
		edit func(*store.PRVerdict)
	}{
		{"clean green", nil, green, false, approve, nil},
		{"clean pending", nil, pending, false, wait, nil},
		{"clean failed", nil, failed, false, ciNote, nil},
		{"nits green", []string{"nit", "nit"}, green, false, approve, nil},
		{"nits pending", []string{"nit"}, pending, false, wait, nil},
		{"nits failed", []string{"nit"}, failed, false, ciNote, nil},
		{"should_fix green", []string{"should_fix", "nit"}, green, false, comment, nil},
		{"should_fix pending", []string{"should_fix"}, pending, false, comment, nil},
		{"should_fix failed", []string{"should_fix"}, failed, false, comment, nil},
		{"blocking green", []string{"blocking"}, green, false, comment, nil},
		{"blocking pending", []string{"blocking"}, pending, false, comment, nil},
		{"blocking failed", []string{"blocking"}, failed, false, comment, nil},
		{"ask_user green", []string{"ask_user"}, green, false, held, nil},
		{"ask_user pending", []string{"ask_user", "nit"}, pending, false, held, nil},
		{"ask_user failed", []string{"ask_user"}, failed, false, held, nil},
		// The parser takes these, but the reviewer didn't say approve or
		// didn't read every path, so neither is clean.
		{"request_changes with only nits", []string{"nit"}, green, false, comment,
			func(v *store.PRVerdict) { v.Verdict = "request_changes" }},
		{"request_changes with no findings", nil, green, false, comment,
			func(v *store.PRVerdict) { v.Verdict = "request_changes" }},
		{"approve with an unreviewed path", nil, green, false, comment,
			func(v *store.PRVerdict) { v.Coverage.Unreviewed = []string{"a.go"} }},
		{"ask_user with blocking", []string{"blocking", "ask_user"}, green, false, held, nil},
		{"unknown CI state waits", nil, HeadChecks{State: CIOther}, false, wait, nil},
		{"own PR clean green", nil, green, true, held, nil},
		{"own PR blocking", []string{"blocking"}, green, true, held, nil},
	} {
		v := verdict(c.sevs...)
		if c.edit != nil {
			c.edit(v)
		}
		got := ForeignReview(v, c.ci, c.own)
		if got.Event == EventRequestChanges {
			t.Errorf("%s: requests changes", c.name)
		}
		if got.Event != c.want.event || got.WaitCI != c.want.waitCI || got.Hold != c.want.hold {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
		if !strings.Contains(got.Note, c.want.note) || c.want.event == EventApprove && got.Note != "" {
			t.Errorf("%s: note %q, want one naming %q", c.name, got.Note, c.want.note)
		}
	}
}

// An Approve with nits puts them inline, and the note leads the body.
func TestBuildReviewApproveNits(t *testing.T) {
	v := sampleVerdict()
	v.Verdict = "approve"
	v.Findings = []store.PRFinding{{Severity: "nit", Where: "internal/client/retry.go:40", Text: "Call n attempts.", Confidence: conf(90)}}
	r, err := BuildReview("lr1", v, reviewDiff, nil, PostOptions{Event: EventApprove, Note: "CI is green @octocat"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Event != EventApprove || len(r.Comments) != 1 || r.Comments[0].Line != 40 {
		t.Fatalf("event %s comments %+v", r.Event, r.Comments)
	}
	if !strings.Contains(r.Body, "CI is green") || strings.Contains(r.Body, "@octocat") {
		t.Fatalf("body lacks the sanitized note:\n%s", r.Body)
	}
}

func TestBuildReviewBadEvent(t *testing.T) {
	if _, err := BuildReview("lr1", sampleVerdict(), reviewDiff, nil, PostOptions{Event: "DISMISS"}); err == nil {
		t.Fatal("an unknown event was taken")
	}
}

// With RequireHead, a PR whose head moved past the verdict's is refused as
// stale and nothing posts. Without it, #494's manual post still goes.
func TestPostVerdictStaleHead(t *testing.T) {
	f := &fakePoster{state: "OPEN", head: revBase}
	_, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil,
		PostOptions{Event: EventApprove, RequireHead: true})
	var refused *ReviewRefused
	if !errors.As(err, &refused) || !refused.Stale || len(f.posted) != 0 || len(f.diffs) != 0 {
		t.Fatalf("%v, posted %d", err, len(f.posted))
	}
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lr1", sampleVerdict(), nil, PostOptions{}); err != nil || len(f.posted) != 1 {
		t.Fatalf("manual post: %v, posted %d", err, len(f.posted))
	}
}

// An Approve at the PR's head posts as one. GitHub refusing an approval of
// your own PR is an error: it isn't retried as anything else.
func TestPostVerdictApprove(t *testing.T) {
	v := sampleVerdict()
	v.Findings = nil
	f := &fakePoster{state: "OPEN", head: revHead}
	res, err := PostVerdict(context.Background(), f, "", revPR, "lr1", v, nil, PostOptions{Event: EventApprove, RequireHead: true})
	if err != nil || res.Event != EventApprove || len(f.posted) != 1 || f.posted[0].Event != EventApprove {
		t.Fatalf("%+v %v", res, err)
	}
	f = &fakePoster{state: "OPEN", head: revHead, ownPR: true}
	if _, err := PostVerdict(context.Background(), f, "", revPR, "lr1", v, nil, PostOptions{Event: EventApprove}); !errors.Is(err, ErrOwnPR) ||
		len(f.posted) != 1 {
		t.Fatalf("own PR approve: %v, posted %d", err, len(f.posted))
	}
}
