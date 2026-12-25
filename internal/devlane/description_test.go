package devlane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

func TestGHLargeUnicodePRBody(t *testing.T) {
	for _, mode := range []string{"create", "edit"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			bin, err := filepath.Abs("../../demo/fake-gh")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			t.Setenv("FAKE_GH_DIR", dir)
			gh := GH{Bin: bin}
			wt := f.worktree(t, "unicode")
			commit(t, wt, "change.txt", "change")
			must(t, wt, "push", "-q", "origin", "HEAD:ak/unicode")
			title, body := "Describe the change", strings.Repeat("\u754c", 50000)+"\n\n"
			l := &store.Lane{Delivery: DeliverPR, Worktree: wt, PRTitle: &title, PRBody: &body}
			if reject := DescriptionReject(l); reject.Feedback != "" {
				t.Fatal(reject.Feedback)
			}
			if mode == "create" {
				if _, err := gh.CreatePR(t.Context(), wt, "main", "ak/unicode", title, body); err != nil {
					t.Fatal(err)
				}
			} else {
				pr, err := gh.CreatePR(t.Context(), wt, "main", "ak/unicode", "Initial title", "Initial description.")
				if err != nil {
					t.Fatal(err)
				}
				if err := gh.EditPR(t.Context(), wt, pr.URL, title, body); err != nil {
					t.Fatal(err)
				}
			}
			pr, err := gh.FindPR(t.Context(), wt, "ak/unicode")
			if err != nil || pr == nil || pr.Title != title || pr.Body != body {
				t.Fatalf("large Unicode body did not round-trip: %v", err)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls.log"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(calls), "--body-file -") || strings.Contains(string(calls), "\u754c") {
				t.Fatal("PR body was not sent outside the command arguments")
			}
		})
	}
}

func TestPRDescriptionGate(t *testing.T) {
	for _, tt := range []struct {
		name, title, body, reason string
	}{
		{"valid", "Let workers write PR descriptions", "Write for reviewers.\n\n## Testing Done\n\n- `go test ./...`", ""},
		{"dash", "Write PR descriptions", "Changed \u2014 for reviewers.", "em-dash"},
		{"title dash", "Write \u2014 descriptions", "Changed.", "em-dash"},
		{"inline dash", "Write descriptions", "Kept `a \u2014 b` exact.", ""},
		{"fenced dash", "Write descriptions", "Output:\n```\nfailed \u2014 retry\n```\n", ""},
		{"quoted list fence dash", "Write descriptions", "> - ~~~\n>   failed \u2014 retry\n>   ~~~", ""},
		{"title inline dash", "Fix `a \u2014 b` output", "Changed.", ""},
		{"title backtick fence dash", "```Fix \u2014 the thing", "Changed.", "pr_title contains an em-dash"},
		{"title tilde fence dash", "~~~ Fix \u2014 it", "Changed.", "pr_title contains an em-dash"},
		{"title fence branch", "```ak/l1abcd fix", "Changed.", "pr_title contains an internal branch name"},
		{"title tilde fence lane ID", "~~~ l1abcde fix", "Changed.", "pr_title contains an internal lane ID"},
		{"title indented lane ID", "    l1abcde fix", "Changed.", "pr_title contains an internal lane ID"},
		{"title inline lane ID", "Fix `l1abcde` names", "Changed.", ""},
		{"title fence semicolon", "```Fix; it", "Changed.", "pr_title contains a semicolon"},
		{"title indented dash", "    Fix \u2014 it", "Changed.", "pr_title contains an em-dash"},
		{"title unclosed inline dash", "Fix ` a \u2014 b", "Changed.", "pr_title contains an em-dash"},
		{"title escaped inline dash", "Fix \\`a \u2014 b\\`", "Changed.", "pr_title contains an em-dash"},
		{"title double inline dash", "Fix ``a ` \u2014 b`` now", "Changed.", ""},
		{"quoted prose dash", "Write descriptions", "> The reviewer said \u2014 fix it.", "em-dash"},
		{"dash after fence", "Write descriptions", "```\na\n```\nChanged \u2014 prose.", "em-dash"},
		{"title semicolon", "Write; descriptions", "Changed.", "semicolon"},
		{"semicolon", "Write descriptions", "Changed; for reviewers.", "semicolon"},
		{"inline", "Write descriptions", "Ran `echo a; echo b`.", ""},
		{"fenced", "Write descriptions", "Ran:\n```sh\necho a; echo b\n```\n", ""},
		{"tilde fence", "Write descriptions", "Ran:\n~~~sh\necho a; echo b\n~~~\n", ""},
		{"fence info", "Write descriptions", "~~~sh; command\n~~~\nProse.", ""},
		{"empty nested fence", "Write descriptions", "- ~~~sh; command\n  ~~~\n\nProse.", ""},
		{"list fence", "Write descriptions", "- ~~~sh\n  echo a; echo b\n  ~~~", ""},
		{"ordered list fence", "Write descriptions", "1. ```sh\n   echo a; echo b\n   ```", ""},
		{"nested list fence", "Write descriptions", "- Commands\n  - ~~~sh\n    echo a; echo b\n    ~~~", ""},
		{"list paragraph fence", "Write descriptions", "- Commands\n\n    ~~~sh\n    echo a; echo b\n    ~~~", ""},
		{"lazy list continuation", "Write descriptions", "- Commands\ncontinued\n    ~~~sh\n    echo a; echo b\n    ~~~", ""},
		{"nested quote fence", "Write descriptions", "> > ~~~sh\n> > echo a; echo b\n> > ~~~", ""},
		{"quoted list fence", "Write descriptions", "> - ~~~sh\n>   echo a; echo b\n>   ~~~", ""},
		{"list quote fence", "Write descriptions", "- > ~~~sh\n  > echo a; echo b\n  > ~~~", ""},
		{"list tab fence", "Write descriptions", "-\t~~~sh\n\techo a; echo b\n\t~~~", ""},
		{"fence content is not a list", "Write descriptions", "- ~~~sh\n  - ~~~\n  echo a; echo b\n  ~~~", ""},
		{"closed list fence", "Write descriptions", "- ~~~sh\n  echo a; echo b\n  ~~~\n\nChanged; prose.", "semicolon"},
		{"list fence ends with container", "Write descriptions", "- ~~~sh\n  echo a; echo b\nChanged; prose.", "semicolon"},
		{"quote fence ends with container", "Write descriptions", "> ~~~sh\n> echo a; echo b\nChanged; prose.", "semicolon"},
		{"prose is not a fence", "Write descriptions", "- Prose ~~~\n  Changed; prose.", "semicolon"},
		{"ordered prose is not a list", "Write descriptions", "Prose\n2. ~~~sh\n   Changed; prose.\n   ~~~", "semicolon"},
		{"nested backticks", "Write descriptions", "Use ``echo `a`; echo b``.", ""},
		{"inline at EOF", "Write descriptions", "Ran `echo a; echo b`", ""},
		{"inline in list", "Write descriptions", "- `echo a; echo b`", ""},
		{"inline cannot cross list items", "Write descriptions", "- Unmatched ` opener\n- Prose; then `.", "semicolon"},
		{"unclosed inline", "Write descriptions", "An unmatched ` is prose; reject it.", "semicolon"},
		{"escaped inline", "Write descriptions", "Escaped \\` is prose; not code \\`.", "semicolon"},
		{"paragraphs", "Write descriptions", "Unmatched ` opener\n\nProse; then `.", "semicolon"},
		{"code boundary", "Write descriptions", "`opener\n```\ncode\n```\nProse; then `.", "semicolon"},
		{"empty title", " \n", "Changed.", "title"},
		{"empty body", "Write descriptions", " \n", "body"},
		{"title at cap", strings.Repeat("x", 256), "Changed.", ""},
		{"title over cap", strings.Repeat("x", 257), "Changed.", "pr_title exceeds the 256-character cap"},
		{"unicode title at cap", strings.Repeat("\u754c", 256), "Changed.", ""},
		{"unicode title over cap", strings.Repeat("\u754c", 257), "Changed.", "pr_title exceeds the 256-character cap"},
		{"large unicode title", strings.Repeat("\u754c", 50000), "Changed.", "pr_title exceeds the 256-character cap"},
		{"oversize", "Write descriptions", strings.Repeat("x", 65537), "65536"},
		{"body at cap", "Write descriptions", strings.Repeat("x", 65536), ""},
		{"unicode characters", "Write descriptions", strings.Repeat("\u00e9", 40000), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l := &store.Lane{ID: "l1", Delivery: DeliverPR, PRTitle: &tt.title, PRBody: &tt.body}
			rej := DescriptionReject(l)
			if tt.reason == "" && rej.Feedback != "" {
				t.Fatal(rej.Feedback)
			}
			if tt.reason != "" && !strings.Contains(rej.Feedback, tt.reason) {
				t.Fatalf("got %q, want %q", rej.Feedback, tt.reason)
			}
		})
	}
}

func TestPRDescriptionBracketCaret(t *testing.T) {
	for _, text := range []string{"[^1]", "[^a-z]"} {
		for _, source := range []string{"body", "template"} {
			t.Run(source+"/"+text, func(t *testing.T) {
				dir := t.TempDir()
				title := "Preserve description text"
				body := text + "\n\n## Testing; plan\n\n- ~~~sh\n  echo a; echo b\n  ~~~"
				if source == "template" {
					writePRTemplate(t, dir, "PULL_REQUEST_TEMPLATE.md", text+"\n\n## Testing; plan\n")
				} else {
					body = strings.ReplaceAll(body, "Testing; plan", "Testing Done")
				}
				l := &store.Lane{Worktree: dir, Delivery: DeliverPR, PRTitle: &title, PRBody: &body}
				original := body
				if reject := DescriptionReject(l); reject.Feedback != "" {
					t.Fatal(reject.Feedback)
				}
				if body != original {
					t.Fatal("the writing check changed the submitted description")
				}
				body += "\n\nInvalid; prose."
				if reject := DescriptionReject(l); !strings.Contains(reject.Feedback, "semicolon") {
					t.Fatal("bracket-caret text disabled ordinary writing checks")
				}
			})
		}
	}
}

// A reply gets the description's writing rules, so code in it may carry an
// em-dash or semicolon and prose may not.
func TestReplyWritingReasons(t *testing.T) {
	l := &store.Lane{ID: "l1", Task: "Fix the bug", Branch: "ak/l1", Worktree: "/w"}
	for _, tt := range []struct{ reply, reason string }{
		{"Kept the output as `a \u2014 b; c`.", ""},
		{"Output:\n\n```\na \u2014 b; c\n```", ""},
		{"Fixed \u2014 thanks.", "em-dash"},
		{"Fixed; thanks.", "semicolon"},
	} {
		reasons := strings.Join(ReplyReasons(l, "reply", tt.reply), "\n")
		if tt.reason == "" && reasons != "" || !strings.Contains(reasons, tt.reason) {
			t.Errorf("reply %q: reasons %q, want %q", tt.reply, reasons, tt.reason)
		}
	}
}

// When the Markdown parser fails, nothing is known to be code, so the raw
// text still gets the em-dash and semicolon checks next to the error.
func TestWritingReasonsParseError(t *testing.T) {
	got := strings.Join(parsedWritingReasons("pr_body", "a \u2014 b; c", "", errors.New("parser failed")), "\n")
	for _, want := range []string{"pr_body: parser failed", "pr_body contains an em-dash", "pr_body contains a semicolon"} {
		if !strings.Contains(got, want) {
			t.Errorf("reasons %q lack %q", got, want)
		}
	}
}

func TestMarkdownParserPanic(t *testing.T) {
	for _, text := range []string{"[^1]", "[^a-z]"} {
		t.Run(text, func(t *testing.T) {
			doc, err := parseMarkdown([]byte(text), panickingMarkdownParser{})
			if doc != nil || err == nil || !strings.Contains(err.Error(), "Markdown parser panicked") {
				t.Fatalf("parser panic did not become an error: doc=%v err=%v", doc, err)
			}
		})
	}
}

// A description that can't be parsed reports the parser error once per field,
// even with a summary to compare. The summary check then
// compares the whole text.
func TestPRDescriptionParseErrorOnce(t *testing.T) {
	newMarkdownParser = func() parser.Parser { return panickingMarkdownParser{} }
	t.Cleanup(func() { newMarkdownParser = markdownParser })
	title, body := "Validate records", "Done."
	l := &store.Lane{Delivery: DeliverPR, Summary: "done", PRTitle: &title, PRBody: &body}
	feedback := DescriptionReject(l).Feedback
	for _, field := range []string{"pr_title", "pr_body"} {
		if n := strings.Count(feedback, field+": Markdown parser panicked"); n != 1 {
			t.Errorf("%s parser error reported %d times, want 1:\n%s", field, n, feedback)
		}
	}
	if !strings.Contains(feedback, "pr_body contains the worker's completion summary") {
		t.Errorf("unparsed body equal to the summary was not rejected:\n%s", feedback)
	}
}

// withoutInlineCode follows GitHub's code spans: only a run of the same length
// closes one, a backslash escapes a backtick outside code but not inside it,
// and an unclosed run stays text.
func TestWithoutInlineCode(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"a `b;` c", "a      c"},
		{"`a``b`", "      "},
		{"``a`b``", "       "},
		{"``a``b``", "     b``"},
		{"`a", "`a"},
		{"`a``", "`a``"},
		{"``a`", "``a`"},
		{"a `b` `c", "a     `c"},
		{"\\`a;` b", "\\`a;` b"},
		{"\\``a;` b", "\\`     b"},
		{"`a\\`b;", "    b;"},
		{"a\\", "a\\"},
		{"`\u00e9`;", "    ;"},
	} {
		if got := withoutInlineCode(tt.in); got != tt.want {
			t.Errorf("withoutInlineCode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

type panickingMarkdownParser struct{ parser.Parser }

func (panickingMarkdownParser) Parse(text.Reader, ...parser.ParseOption) ast.Node {
	panic("test parser failure")
}

func TestPRBodyUsesWorkerProse(t *testing.T) {
	f := newFixture(t)
	s := openStore(t)
	forge := &fakeForge{origin: f.origin, prs: map[string]*PR{}}
	wt := f.worktree(t, "body-check")
	l := f.newLane(t, s, "body-check", wt)
	body := "Workers write the description for reviewers.\n\n## Testing Done\n\n- `go test ./...`\n"
	l.PRBody = &body
	commit(t, wt, "change.txt", "change")
	d, err := Deliver(t.Context(), s, 1, l, forge, "Internal status for the kernel")
	if err != nil || d.Reject.Feedback != "" || d.PRURL == "" {
		t.Fatalf("delivery failed: %+v %v", d, err)
	}
	if forge.body != body {
		t.Fatalf("body = %q, want %q", forge.body, body)
	}
}

func TestPRInternalContentGate(t *testing.T) {
	task := "Please update the request handler to validate incoming records before saving them to the database."
	summary := "Added validation and committed the fix."
	for _, tt := range []struct{ name, content, reason string }{
		{"lane id", "Finished lc0a2b2.", "lane ID"},
		{"other lane", "Finished labcdef.", "lane ID"},
		{"review lane", "Reviewed l123abc-r2.", "lane ID"},
		{"judge lane", "Checked l123abc-j3.", "lane ID"},
		{"branch", "Changed ak/lc0a2b2.", "branch"},
		{"other branch", "Changed ak/labcdef.", "branch"},
		{"worktree", "Changed /worktrees/lc0a2b2/src.", "worktree path"},
		{"task heading", "## Task\n\nExplain the fix.", "Task or Brief heading"},
		{"brief heading", "### Brief ###\n\nExplain the fix.", "Task or Brief heading"},
		{"setext heading", "Task\n====\n\nExplain the fix.", "Task or Brief heading"},
		{"quoted heading", "> ## Brief\n>\n> Explain the fix.", "Task or Brief heading"},
		{"formatted heading", "## **Task**\n\nExplain the fix.", "Task or Brief heading"},
		{"summary", summary, "completion summary"},
		{"copied task", "We did this:\n" + task, "task text"},
		{"copied task window", "update the request handler to validate incoming records before saving them to the database", "task text"},
		{"commit status", "Committed abcdef123 on the branch.", "status-note phrasing"},
		{"clean status", "The worktree is clean.", "status-note phrasing"},
		{"push status", "Nothing pushed.", "status-note phrasing"},
		{"title label", "PR title: Describe the change", "status-note phrasing"},
		{"body label", "PR description: Describe the change", "status-note phrasing"},
		{"old footer", "Opened by agent-kernel for lane lc0a2b2.", "status-note phrasing"},
	} {
		for _, field := range []string{"title", "body"} {
			t.Run(tt.name+"/"+field, func(t *testing.T) {
				title, body := "Validate records before saving", "Reject invalid records before saving them.\n\n## Testing Done\n\n- `go test ./...`"
				if field == "title" {
					title = tt.content
				} else {
					body = tt.content + "\n\n## Testing Done\n\n- `go test ./...`"
				}
				l := &store.Lane{ID: "lc0a2b2", Branch: "ak/lc0a2b2", Worktree: "/worktrees/lc0a2b2",
					Task: task, Summary: summary, Delivery: DeliverPR, PRTitle: &title, PRBody: &body}
				if reject := DescriptionReject(l); !strings.Contains(reject.Feedback, tt.reason) {
					t.Fatalf("rejection %q lacks %q", reject.Feedback, tt.reason)
				}
				title, body = "Validate records before saving", "Reject invalid records before saving them.\n\n## Testing Done\n\n- `go test ./...`"
				if reject := DescriptionReject(l); reject.Feedback != "" {
					t.Fatal(reject.Feedback)
				}
			})
		}
	}
}

func TestPRInternalContentInCode(t *testing.T) {
	task := "Please update the request handler to validate incoming records before saving them to the database."
	summary := "Added validation and committed the fix."
	content := "lc0a2b2 ak/lc0a2b2 /worktrees/lc0a2b2\n## Task\n## Brief\nCommitted abcdef on the branch\nworktree is clean\nNothing pushed\nPR title: example\nPR description: example\n" + task + "\n" + summary
	for _, body := range []string{
		"Examples:\n\n~~~text\n" + content + "\n~~~\n\n## Testing Done\n\n- `go test ./...`",
		"Examples: `" + strings.ReplaceAll(content, "\n", " ") + "`.\n\n## Testing Done\n\n- `go test ./...`",
		"## `Task`\n\nDescribe the code example.\n\n## Testing Done\n\n- `go test ./...`",
	} {
		title := "Validate records before saving"
		l := &store.Lane{ID: "lc0a2b2", Branch: "ak/lc0a2b2", Worktree: "/worktrees/lc0a2b2",
			Task: task, Summary: summary, Delivery: DeliverPR, PRTitle: &title, PRBody: &body}
		if reject := DescriptionReject(l); reject.Feedback != "" {
			t.Fatal(reject.Feedback)
		}
	}
}

func TestPRAdoptedDescriptionReuse(t *testing.T) {
	original := "Uploads retry when the server returns a temporary error and wait before making another request."
	title := "Retry interrupted uploads"
	body := original + "\n\nStop retrying after three attempts.\n\n## Testing Done\n\n- `go test ./...`"
	l := &store.Lane{Delivery: DeliverPR, PRURL: "https://example.invalid/pull/1", Task: original,
		Branch: "ak/lc0a2b2", PRTitle: &title, PRBody: &body}
	if reject := DescriptionReject(l); !strings.Contains(reject.Feedback, "copied task text") {
		t.Fatalf("ordinary follow-up bypassed the task-copy check: %+v", reject)
	}
	l.FollowSeen = (FollowSeen{Adopted: true}).Encode()
	if reject := DescriptionReject(l); reject.Feedback != "" {
		t.Fatalf("adopted description reuse failed: %+v", reject)
	}
	body += "\n\nChanged on " + l.Branch + "."
	if reject := DescriptionReject(l); !strings.Contains(reject.Feedback, "internal branch name") ||
		strings.Contains(reject.Feedback, "copied task text") {
		t.Fatalf("adoption exempted more than original PR prose: %+v", reject)
	}
}

func TestPRSummaryCopyBoundaries(t *testing.T) {
	for _, tt := range []struct {
		summary, body string
		reject        bool
	}{
		{"Fixed validation", "Fixed validation.\n\n## Testing Done\n\n- `go test ./...`", true},
		{"Uploads now retry", "Uploads now retry on 503.\n\n## Testing Done\n\n- `go test ./...`", false},
		{"Uploads now retry", "Uploads now retry.\n\nRequests back off after a 503.\n\n## Testing Done\n\n- `go test ./...`", false},
		{"Uploads now retry", "UPLOADS\nnow retry.\n\n## Testing Done\n\n- `go test ./...`", true},
		{"done", "done\n\n## Testing Done\n\n- `go test ./...`", true},
		{"done", "done\n\nUploads retry after a 503.\n\n## Testing Done\n\n- `go test ./...`", false},
		{"done", "Reject invalid records.\n\n## Testing Done\n\n- `go test ./...`", false},
		{"fixed", "Reject invalid records that weren't fixed before saving.\n\n## Testing Done\n\n- `go test ./...`", false},
	} {
		title := "Validate records"
		l := &store.Lane{Delivery: DeliverPR, Summary: tt.summary, PRTitle: &title, PRBody: &tt.body}
		if reject := DescriptionReject(l); (reject.Feedback != "") != tt.reject {
			t.Fatalf("summary %q: %+v", tt.summary, reject)
		}
	}
}

func TestPRMissingTextDoesNotUseInternalNotes(t *testing.T) {
	l := &store.Lane{ID: "lc0a2b2", Delivery: DeliverPR, Title: "Internal title",
		Summary: "Committed the fix", Task: "The complete task brief"}
	reject := DescriptionReject(l)
	if !strings.Contains(reject.Feedback, "pr_title is empty") || !strings.Contains(reject.Feedback, "pr_body is empty") {
		t.Fatalf("missing PR text was not rejected: %+v", reject)
	}
	if l.PRTitle != nil || l.PRBody != nil {
		t.Fatal("internal notes were used as fallback PR text")
	}
}

func TestPREditRetryFindsLandedEdit(t *testing.T) {
	f := newFixture(t)
	s := openStore(t)
	forge := &fakeForge{origin: f.origin, prs: map[string]*PR{}}
	wt := f.worktree(t, "edit")
	l := f.newLane(t, s, "edit", wt)
	commit(t, wt, "first.txt", "first")
	d, err := Deliver(t.Context(), s, 1, l, forge, "")
	if err != nil || d.PRURL == "" {
		t.Fatalf("initial delivery: %+v %v", d, err)
	}
	l.PRURL = d.PRURL
	title, body := "Update the description", "Describe the fix for reviewers."
	l.PRTitle, l.PRBody = &title, &body
	head := commit(t, wt, "fix.txt", "fix")
	forge.crashEdit = true
	if _, err := Deliver(t.Context(), s, 2, l, forge, "internal status"); err == nil {
		t.Fatal("expected the edit's interrupted result")
	}
	if forge.editHead != head {
		t.Fatal("description edit ran before the push landed")
	}
	d, err = Deliver(t.Context(), s, 3, l, forge, "internal status")
	if err != nil || d.Head != head || forge.edits != 1 {
		t.Fatalf("retry: %+v %v, edits=%d", d, err, forge.edits)
	}
}

func TestPRBranchNameToken(t *testing.T) {
	for _, tt := range []struct {
		prose, branch string
		want          bool
	}{
		{"This change fixes uploads.", "fix", false},
		{"Pushed to fix-uploads.", "fix", false},
		{"Pushed to fix-uploads.", "fix-uploads", true},
		{"Pushed to fix-uploads", "fix-uploads", true},
		{"See (fix-uploads) here.", "fix-uploads", true},
		{"Pushed to fix-uploads-2.", "fix-uploads", false},
		{"Pushed to fix-uploads.v2", "fix-uploads", false},
		{"Pushed to my/fix-uploads.", "fix-uploads", false},
		{"Fixes fix and fix-uploads.", "fix-uploads", true},
		{"anything", "", false},
	} {
		if got := containsBranch(tt.prose, tt.branch); got != tt.want {
			t.Errorf("containsBranch(%q, %q) = %v, want %v", tt.prose, tt.branch, got, tt.want)
		}
	}
}

func TestPRAdoptedShortBranch(t *testing.T) {
	title := "Retry interrupted uploads"
	body := "This change fixes uploads that stop on a temporary error. It is a small fix.\n\n## Testing Done\n\n- `go test ./...`"
	l := &store.Lane{Delivery: DeliverPR, PRURL: "https://example.invalid/pull/1", Branch: "fix",
		PRTitle: &title, PRBody: &body, FollowSeen: (FollowSeen{Adopted: true}).Encode()}
	if reject := DescriptionReject(l); reject.Feedback != "" {
		t.Fatalf("adopted lane with branch %q rejected ordinary prose: %+v", l.Branch, reject)
	}
	l.FollowSeen = ""
	l.Branch = "fix-uploads"
	body = "Pushed to fix-uploads.\n\n## Testing Done\n\n- `go test ./...`"
	if reject := DescriptionReject(l); !strings.Contains(reject.Feedback, "internal branch name") {
		t.Fatalf("lane branch in prose not rejected: %+v", reject)
	}
}
