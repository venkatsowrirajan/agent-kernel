package devlane

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// PRReviewPoster posts a review lane's typed verdict on its PR as one GitHub
// review, on the captain's command (docs/checks-and-review.md, "Posting a
// review").
type PRReviewPoster interface {
	PRDescription(ctx context.Context, dir, prURL string) (*PR, error)
	// CompareDiff is the unified diff of head against its merge base with
	// base, as GitHub shows a PR's files.
	CompareDiff(ctx context.Context, dir, prURL, base, head string) (string, error)
	// PRReviews lists the PR's reviews, each marked Mine when the account
	// that posts reviews wrote it.
	PRReviews(ctx context.Context, dir, prURL string) ([]PostedReview, error)
	// PostReview sends r and returns the review GitHub made. A REQUEST_CHANGES
	// GitHub refuses on the poster's own PR fails with ErrOwnPR.
	PostReview(ctx context.Context, dir, prURL string, r ReviewRequest) (*PostedReview, error)
}

var _ PRReviewPoster = GH{}

// ErrOwnPR is GitHub's 422 for a changes request on the poster's own PR.
var ErrOwnPR = errors.New("GitHub refuses a changes request on your own PR")

// ReviewRequest is the body of POST /repos/{o}/{r}/pulls/{n}/reviews.
type ReviewRequest struct {
	CommitID string          `json:"commit_id"`
	Event    string          `json:"event"`
	Body     string          `json:"body"`
	Comments []ReviewComment `json:"comments"`
}

// ReviewComment is one comment of a ReviewRequest, on a RIGHT-side line of
// the PR's diff.
type ReviewComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Side string `json:"side"`
	Body string `json:"body"`
}

// PostedReview is a review on the PR.
type PostedReview struct {
	ID     int64  `json:"id"`
	Body   string `json:"body"`
	URL    string `json:"html_url"`
	Author string `json:"author"`
	Mine   bool   `json:"-"`
}

// Review events. A lane's own verdict, posted by hand, never approves:
// GitHub refuses an approval of your own PR. Only ForeignReview, for
// someone else's PR, gives EventApprove.
const (
	EventRequestChanges = "REQUEST_CHANGES"
	EventComment        = "COMMENT"
	EventApprove        = "APPROVE"
)

const (
	reviewMarker     = "<!-- agent-kernel review "
	maxFindingText   = 4000
	maxReviewBody    = 60000
	reviewAttributed = "_Automated review from agent-kernel's AI reviewer on lane %s, not written by a person._"
)

// ReviewTag is the hidden marker a posted review of lane laneID at head
// carries, so a second post of it is refused.
func ReviewTag(laneID, head string) string {
	return fmt.Sprintf("%slane=%s head=%s -->", reviewMarker, laneID, head)
}

// whereRE is a finding's path:line, or path:start-end, whose first line it
// anchors to. A line has at most nine digits, so it always fits an int.
// The classes are spelled out, as in the verdict schema's where, so they
// mean the same in any regex dialect.
var whereRE = regexp.MustCompile(`^([^\t\n\f\r ](?:[^\n]*[^\t\n\f\r ])?):([1-9][0-9]{0,8})(?:-([1-9][0-9]{0,8}))?$`)

// FindingLine splits a finding's where into its path and line. ok is false
// when it names no line.
func FindingLine(where string) (path string, line int, ok bool) {
	m := whereRE.FindStringSubmatch(strings.TrimSpace(where))
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return "", 0, false
	}
	if m[3] != "" {
		if end, err := strconv.Atoi(m[3]); err != nil || end < n {
			return "", 0, false
		}
	}
	return strings.TrimPrefix(m[1], "./"), n, true
}

// lineTail is a numeric-looking tail after a where's last colon, with no
// slash after it, so it can only be meant as a line. Any other tail, as in
// dir/a:b.go, is part of a file name.
var lineTail = regexp.MustCompile(`:[\t\n\f\r ]*[-0-9][^:/]*$`)

// BadAnchor says why a finding's where tries to name a line but doesn't
// name an exact one, or "". A bare path and "." name no line and pass: the
// verdict schema allows them for a missing test, a deleted line, a
// whole-file issue or a limitation.
func BadAnchor(where string) string {
	w := strings.TrimSpace(where)
	if !lineTail.MatchString(w) {
		return ""
	}
	if _, _, ok := FindingLine(w); ok {
		return ""
	}
	if m := whereRE.FindStringSubmatch(w); m != nil && m[3] != "" {
		start, err1 := strconv.Atoi(m[2])
		end, err2 := strconv.Atoi(m[3])
		if err1 == nil && err2 == nil && end < start {
			return fmt.Sprintf("where %q has a line range that ends before it starts", clipText(w, 80))
		}
	}
	return fmt.Sprintf("where %q names a line that isn't a path:line or path:start-end with lines from 1 to 999999999", clipText(w, 80))
}

// RightLines maps each path a unified diff leaves at its new side to the
// line numbers a review comment can take on the RIGHT side: added and
// context lines. A renamed file counts under its new path. A deleted file
// has none.
func RightLines(diff string) (map[string]map[int]bool, error) {
	out := map[string]map[int]bool{}
	var path string
	var oldLeft, newLeft, line int
	sc := bufio.NewScanner(strings.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	// mark records a right-side line. A deleted file's hunks have no path
	// and no right side.
	mark := func() {
		if path != "" {
			out[path][line] = true
		}
		line++
	}
	for sc.Scan() {
		s := strings.TrimSuffix(sc.Text(), "\r")
		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(s, "\\"):
				// "\ No newline at end of file"
			case strings.HasPrefix(s, "+"):
				mark()
				newLeft--
			case strings.HasPrefix(s, "-"):
				oldLeft--
			case s == "" || strings.HasPrefix(s, " "):
				mark()
				oldLeft--
				newLeft--
			default:
				return nil, fmt.Errorf("diff line %q in a hunk of %s", clipText(s, 40), path)
			}
			continue
		}
		switch {
		case strings.HasPrefix(s, "diff --git "):
			path = ""
		case strings.HasPrefix(s, "+++ "):
			p, err := diffPath(strings.TrimPrefix(s, "+++ "))
			if err != nil {
				return nil, err
			}
			path = p
			if path != "" && out[path] == nil {
				out[path] = map[int]bool{}
			}
		case strings.HasPrefix(s, "@@ "):
			o, n, start, err := hunkHeader(s)
			if err != nil {
				return nil, err
			}
			oldLeft, newLeft, line = o, n, start
		}
	}
	return out, sc.Err()
}

var hunkRE = regexp.MustCompile(`^@@ -[0-9]+(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

// hunkHeader reads a hunk's old and new line counts and its first new line.
func hunkHeader(s string) (oldN, newN, start int, err error) {
	m := hunkRE.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, 0, fmt.Errorf("bad hunk header %q", clipText(s, 60))
	}
	count := func(c string) int {
		if c == "" {
			return 1
		}
		n, _ := strconv.Atoi(c)
		return n
	}
	start, _ = strconv.Atoi(m[2])
	return count(m[1]), count(m[3]), start, nil
}

// diffPath is the path a ---/+++ header names, without its b/ prefix, or ""
// for /dev/null. git quotes a path with unusual characters.
func diffPath(s string) (string, error) {
	s = strings.TrimSuffix(s, "\t")
	if strings.HasPrefix(s, `"`) {
		u, err := strconv.Unquote(s)
		if err != nil {
			return "", fmt.Errorf("bad diff path %s", clipText(s, 60))
		}
		s = u
	}
	if s == "/dev/null" {
		return "", nil
	}
	_, p, ok := strings.Cut(s, "/")
	if !ok {
		return "", fmt.Errorf("bad diff path %s", clipText(s, 60))
	}
	return p, nil
}

// ReviewEvent is the event a verdict posts with: a changes request when it
// has a blocking or should_fix finding, else a comment. Never an approval.
func ReviewEvent(v *store.PRVerdict) string {
	if v.Count("blocking")+v.Count("should_fix") > 0 {
		return EventRequestChanges
	}
	return EventComment
}

// ForeignPost is how a verdict goes out on a PR the kernel reviews for the
// user: its event, a note for the review's body, and whether it waits.
type ForeignPost struct {
	Event string
	// Note names the failing checks when CI turned an Approve into a
	// comment, else "".
	Note string
	// WaitCI: the Approve waits until CI at the head settles.
	WaitCI bool
	// Hold: the review waits for the user whatever the repo's review_post
	// says, for an ask_user finding or the user's own PR.
	Hold bool
}

// ForeignReview maps verdict v and CI at its head to the review it posts.
// own is set when the PR is the user's own. A clean verdict (v.Clean: the
// reviewer said approve, with no blocking, should_fix or ask_user finding
// and no path left unreviewed) approves once CI is green, with any nits
// inline: it waits while CI is pending and comments, naming the failing
// checks, when CI fails. Anything else comments. It never requests
// changes, and it never approves the user's own PR.
func ForeignReview(v *store.PRVerdict, ci HeadChecks, own bool) ForeignPost {
	hold := own || v.Count("ask_user") > 0
	if hold || !v.Clean() {
		return ForeignPost{Event: EventComment, Hold: hold}
	}
	switch ci.State {
	case CIPass:
		return ForeignPost{Event: EventApprove}
	case CIFail:
		return ForeignPost{Event: EventComment, Note: fmt.Sprintf("No findings to fix, but CI fails at %s: %s.",
			short7(v.HeadSHA), strings.Join(ci.Failing, ", "))}
	}
	return ForeignPost{Event: EventApprove, WaitCI: true}
}

// PostOptions change how PostVerdict posts. The zero value posts the
// event ReviewEvent gives, on any head.
type PostOptions struct {
	Event string // "" for ReviewEvent(v)
	// Note is a line the body leads with, such as ForeignPost's. It is
	// sanitized like the verdict's words.
	Note string
	// RequireHead refuses the post, as stale, when the PR's head is no
	// longer the verdict's.
	RequireHead bool
}

// BuildReview turns lane laneID's verdict v into one review at v's head.
// Each finding whose path:line falls on a RIGHT-side line of diff becomes
// a comment there; the rest are listed in the body. The verdict's words are
// the worker's, so they are sanitized and what looks like a secret in env is
// redacted.
func BuildReview(laneID string, v *store.PRVerdict, diff string, env []string, opts PostOptions) (ReviewRequest, error) {
	event := opts.Event
	switch event {
	case "":
		event = ReviewEvent(v)
	case EventComment, EventApprove, EventRequestChanges:
	default:
		return ReviewRequest{}, fmt.Errorf("unknown review event %q", event)
	}
	lines, err := RightLines(diff)
	if err != nil {
		return ReviewRequest{}, fmt.Errorf("read the PR diff at %s: %w", short7(v.HeadSHA), err)
	}
	// GitHub shows the text with comments gone, references decoded and
	// backslash escapes dropped, which can join a split or encoded secret.
	// So redact the raw text and that rendered view, then escape the view
	// whole, so the review shows just what was redacted. This catches an
	// accidental leak, not a worker hiding a secret on purpose.
	words := func(s string) string {
		v, ok := renderedView(Redact(s, env))
		if !ok {
			return withheld
		}
		return clipText(strings.TrimSpace(escapeAll(Redact(v, env))), maxFindingText)
	}
	// GitHub shows a code span as written, so a path keeps its & and
	// backslashes there. It shows the raw text, redacted, unless its
	// rendered view still holds a secret, or it holds a comment that
	// could pass for another review's marker.
	code := func(s string) string {
		raw := stripControl(Redact(s, env))
		if v, ok := renderedView(raw); !ok || Redact(v, env) != v || strings.Contains(raw, "<!--") {
			return codeSpan(withheld)
		}
		return codeSpan(oneLine(clipText(raw, maxFindingText)))
	}
	r := ReviewRequest{CommitID: v.HeadSHA, Event: event, Comments: []ReviewComment{}}
	var off []string
	for _, sev := range []string{"blocking", "should_fix", "ask_user", "nit"} {
		for _, f := range v.Findings {
			if f.Severity != sev {
				continue
			}
			if path, n, ok := FindingLine(f.Where); ok && lines[path][n] {
				r.Comments = append(r.Comments, ReviewComment{Path: path, Line: n, Side: "RIGHT",
					Body: fmt.Sprintf("**%s** %s", sev, words(f.Text))})
				continue
			}
			if sev == "ask_user" {
				continue // listed with the ask-user questions
			}
			off = append(off, fmt.Sprintf("- **%s** %s: %s", sev, code(f.Where), oneLine(words(f.Text))))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, reviewAttributed+"\n\n", laneID)
	fmt.Fprintf(&b, "**Verdict:** %s at `%s`\n\n", v.Verdict, v.HeadSHA)
	if opts.Note != "" {
		b.WriteString(oneLine(words(opts.Note)) + "\n\n")
	}
	if v.Risk != nil {
		fmt.Fprintf(&b, "**Risk:** %s. %s\n\n", v.Risk.Level, oneLine(words(v.Risk.Reason)))
	}
	fmt.Fprintf(&b, "**Findings:** %d blocking, %d should-fix, %d ask-user, %d nits. %d on changed lines below.\n\n",
		v.Count("blocking"), v.Count("should_fix"), v.Count("ask_user"), v.Count("nit"), len(r.Comments))
	if v.Coverage != nil {
		fmt.Fprintf(&b, "**Validation:** read %d changed paths", len(v.Coverage.Reviewed))
		if len(v.Coverage.Unreviewed) == 0 {
			b.WriteString(", none left unreviewed.\n\n")
		} else {
			un := make([]string, len(v.Coverage.Unreviewed))
			for i, p := range v.Coverage.Unreviewed {
				un[i] = code(p)
			}
			fmt.Fprintf(&b, ". Not reviewed: %s.\n\n", strings.Join(un, ", "))
		}
	}
	if v.Count("ask_user") > 0 {
		b.WriteString("**Ask-user questions:**\n\n")
		for _, f := range v.Findings {
			if f.Severity != "ask_user" {
				continue
			}
			if path, n, ok := FindingLine(f.Where); ok && lines[path][n] {
				fmt.Fprintf(&b, "- %s\n", oneLine(words(f.Text)))
			} else {
				fmt.Fprintf(&b, "- %s (%s, not on a changed line)\n", oneLine(words(f.Text)), code(f.Where))
			}
		}
		b.WriteString("\n")
	}
	if len(off) > 0 {
		b.WriteString("**Not on a changed line:**\n\n" + strings.Join(off, "\n") + "\n\n")
	}
	r.Body = clipText(strings.TrimRight(b.String(), "\n"), maxReviewBody) + "\n\n" + ReviewTag(laneID, v.HeadSHA)
	return r, nil
}

// oneLine keeps a list item on its line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// withheld stands in for worker text too deeply encoded, or holding a
// secret in a code span.
const withheld = "[withheld]"

func short7(sha string) string { return sha[:min(7, len(sha))] }

// ReviewPost is what posting a review did.
type ReviewPost struct {
	URL      string
	Event    string // the event GitHub took
	Comments int    // findings anchored on changed lines
	Body     int    // findings listed in the body
	Note     string // why the event isn't the one the verdict asked for, or ""
}

// endsWithTag reports whether body's last line is tag, as BuildReview
// writes it. A tag elsewhere is quoted text, not this review's marker.
func endsWithTag(body, tag string) bool {
	body = strings.TrimRight(body, " \t\r\n")
	return strings.TrimSpace(body[strings.LastIndex(body, "\n")+1:]) == tag
}

// ReviewRefused is a refusal to post, in the kernel's words. Already holds
// the posted review's URL when one carries the marker.
type ReviewRefused struct {
	Msg     string
	Already string
	// Stale: the PR's head moved past the verdict's.
	Stale bool
}

func (e *ReviewRefused) Error() string { return e.Msg }

// PostVerdict posts lane laneID's verdict v on the PR at prURL as one review
// at v's head. It refuses a closed or merged PR and a PR that already holds
// a review of the posting account's with this lane and head's marker, so a
// retry after a crash posts nothing once GitHub lists the first review.
// Another author's review with the marker doesn't count. Two calls side by
// side would both miss it: the caller runs one per lane at a time. The
// diff runs from the PR's own base, not the one the worker named. A
// changes request GitHub refuses on the poster's own PR goes again as a
// comment, and the result says so. An approval GitHub refuses is an error.
func PostVerdict(ctx context.Context, f PRReviewPoster, dir, prURL, laneID string, v *store.PRVerdict, env []string,
	opts PostOptions) (*ReviewPost, error) {
	pr, err := f.PRDescription(ctx, dir, prURL)
	if err != nil {
		return nil, err
	}
	if pr.State != "OPEN" {
		return nil, &ReviewRefused{Msg: fmt.Sprintf("%s is %s; the kernel posts reviews only on an open PR", prURL, strings.ToLower(pr.State))}
	}
	if pr.BaseRefOid == "" {
		return nil, fmt.Errorf("%s: gh gave no base commit", prURL)
	}
	if opts.RequireHead && pr.HeadRefOid != v.HeadSHA {
		return nil, &ReviewRefused{Msg: fmt.Sprintf("%s's head moved to %s after the review of %s; the review isn't posted",
			prURL, short7(pr.HeadRefOid), short7(v.HeadSHA)), Stale: true}
	}
	posted, err := f.PRReviews(ctx, dir, prURL)
	if err != nil {
		return nil, err
	}
	tag := ReviewTag(laneID, v.HeadSHA)
	for _, p := range posted {
		if p.Mine && endsWithTag(p.Body, tag) {
			return nil, &ReviewRefused{Msg: fmt.Sprintf("%s already has this lane's review of %s: %s", prURL, short7(v.HeadSHA), p.URL),
				Already: p.URL}
		}
	}
	diff, err := f.CompareDiff(ctx, dir, prURL, pr.BaseRefOid, v.HeadSHA)
	if err != nil {
		return nil, err
	}
	r, err := BuildReview(laneID, v, diff, env, opts)
	if err != nil {
		return nil, err
	}
	res := &ReviewPost{Event: r.Event, Comments: len(r.Comments), Body: len(v.Findings) - len(r.Comments)}
	got, err := f.PostReview(ctx, dir, prURL, r)
	if errors.Is(err, ErrOwnPR) && r.Event == EventRequestChanges {
		r.Event, res.Event = EventComment, EventComment
		res.Note = "GitHub refuses a changes request on your own PR, so it went as a comment"
		got, err = f.PostReview(ctx, dir, prURL, r)
	}
	if err != nil {
		return nil, err
	}
	res.URL = got.URL
	return res, nil
}

// CompareDiff reads GitHub's diff of base...head in the PR's repo.
func (g GH) CompareDiff(ctx context.Context, dir, prURL, base, head string) (string, error) {
	host, repo, _, err := ParsePRURL(prURL)
	if err != nil {
		return "", err
	}
	out, err := g.run(ctx, dir, "api", "--hostname", host, "-H", "Accept: application/vnd.github.diff",
		fmt.Sprintf("repos/%s/compare/%s...%s", repo, base, head))
	return out, limited(err)
}

// PRReviews lists the PR's reviews, every page, marking those gh's account
// on the PR's host wrote.
func (g GH) PRReviews(ctx context.Context, dir, prURL string) ([]PostedReview, error) {
	host, repo, n, err := ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	login, err := g.Login(ctx, dir, host)
	if err != nil {
		return nil, err
	}
	var out []PostedReview
	err = g.apiEach(ctx, dir, host, fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", repo, n),
		`.[] | {id, body, html_url, author: .user.login}`, func(v json.RawMessage) error {
			var r PostedReview
			if err := json.Unmarshal(v, &r); err != nil {
				return err
			}
			r.Mine = strings.EqualFold(r.Author, login)
			out = append(out, r)
			return nil
		})
	return out, err
}

// PostReview sends r as the PR's new review.
func (g GH) PostReview(ctx context.Context, dir, prURL string, r ReviewRequest) (*PostedReview, error) {
	host, repo, n, err := ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	out, err := g.runInput(ctx, dir, bytes.NewReader(body), "api", "--hostname", host, "-X", "POST", "--input", "-",
		fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, n))
	if err != nil {
		if ctx.Err() == nil && strings.Contains(err.Error(), "(HTTP 422)") && strings.Contains(err.Error(), "own pull request") {
			return nil, fmt.Errorf("%w: %v", ErrOwnPR, err)
		}
		return nil, limited(err)
	}
	var p PostedReview
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return nil, fmt.Errorf("parse the review posted on %s: %w", prURL, err)
	}
	return &p, nil
}
