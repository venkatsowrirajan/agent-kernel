package devlane

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMergeStateReadsNullsAsUnknown(t *testing.T) {
	const url = "https://github.example/o/r/pull/12"
	for _, tc := range []struct {
		name, out string
		want      MergeState
		err       string
	}{
		{name: "clean", out: `{"state":"OPEN","headRefOid":"abc","baseRefName":"main","isDraft":false,"mergeable":"MERGEABLE",
"mergeStateStatus":"CLEAN","reviewDecision":"APPROVED","isMergeQueueEnabled":false,
"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[{"isResolved":true},{"isResolved":false}]}}`,
			want: MergeState{State: "OPEN", Head: "abc", Base: "main", Status: "CLEAN", Mergeable: "MERGEABLE",
				ReviewDecision: "APPROVED", UnresolvedThreads: 1}},
		{name: "nulls", out: `{"state":"OPEN","headRefOid":"abc","baseRefName":"main","isDraft":true,"mergeable":null,
"mergeStateStatus":null,"reviewDecision":null,"isMergeQueueEnabled":true,"reviewThreads":{"nodes":[]}}`,
			want: MergeState{State: "OPEN", Head: "abc", Base: "main", Status: MergeUnknown, Mergeable: MergeUnknown,
				Draft: true, MergeQueue: true}},
		{name: "unknown", out: `{"state":"OPEN","mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN","reviewThreads":{"nodes":[]}}`,
			want: MergeState{State: "OPEN", Status: MergeUnknown, Mergeable: MergeUnknown}},
		{name: "too many threads", out: `{"state":"OPEN","reviewThreads":{"pageInfo":{"hasNextPage":true},"nodes":[]}}`,
			err: "over 100 review threads"},
		{name: "no PR", out: `null`, err: ErrPRNotFound.Error()},
		{name: "odd state", out: `{"state":"DRAFT","reviewThreads":{"nodes":[]}}`, err: "unknown PR state"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, log := fakeGH(t, map[string]string{".data.repository.pullRequest": tc.out})
			m, err := gh.MergeState(t.Context(), t.TempDir(), url)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("got %+v, %v; want error %q", m, err, tc.err)
				}
				return
			}
			if err != nil || *m != tc.want {
				t.Fatalf("got %+v, %v; want %+v", m, err, tc.want)
			}
			b, _ := os.ReadFile(log)
			if !strings.Contains(string(b), "--hostname github.example graphql") || !strings.Contains(string(b), "-F number=12") ||
				!strings.Contains(string(b), "mergeStateStatus") {
				t.Fatalf("gh calls:\n%s", b)
			}
		})
	}
}

func TestCanBypass(t *testing.T) {
	const url = "https://github.com/o/r/pull/3"
	r := "repos/o/r"
	unprotected := `{"classic":false}`
	for _, tc := range []struct {
		name    string
		answers map[string]string
		can     bool
		why     string
		err     bool
	}{
		{name: "no rules", answers: map[string]string{r + "/rules/branches/main?per_page=100": "", r + "/branches/main": unprotected},
			why: "0 ruleset(s)"},
		{name: "rulesets bind the token", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "7\n7\n9",
			r + "/rulesets/7?includes_parents=true": `{"can":"never"}`,
			r + "/rulesets/9?includes_parents=true": `{"can":"never"}`,
			r + "/branches/main":                    unprotected,
		}, why: "2 ruleset(s)"},
		{name: "ruleset bypass", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "7",
			r + "/rulesets/7?includes_parents=true": `{"can":"always"}`,
		}, can: true, why: `ruleset 7 on main reads current_user_can_bypass "always"`},
		{name: "ruleset bypass unset", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "7",
			r + "/rulesets/7?includes_parents=true": `{"can":null}`,
		}, can: true, why: "current_user_can_bypass nothing"},
		{name: "ruleset unreadable", answers: map[string]string{r + "/rules/branches/main?per_page=100": "7"},
			can: true, why: "the bypass read failed", err: true},
		{name: "rules unreadable", answers: map[string]string{}, can: true, why: "the bypass read failed", err: true},
		{name: "protection binds admins", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "",
			r + "/branches/main":                    `{"classic":true}`,
			r + "/branches/main/protection":         `{"enforce_admins":true,"allowed":0}`,
		}, why: "0 ruleset(s)"},
		{name: "protection spares admins", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "",
			r + "/branches/main":                    `{"classic":true}`,
			r + "/branches/main/protection":         `{"enforce_admins":false,"allowed":0}`,
		}, can: true, why: "doesn't enforce its rules for admins"},
		{name: "protection allows skipping", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "",
			r + "/branches/main":                    `{"classic":true}`,
			r + "/branches/main/protection":         `{"enforce_admins":true,"allowed":1}`,
		}, can: true, why: "skip its pull request rules"},
		{name: "protection unreadable", answers: map[string]string{
			r + "/rules/branches/main?per_page=100": "",
			r + "/branches/main":                    `{"classic":true}`,
		}, can: true, why: "the bypass read failed", err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gh, _ := fakeGH(t, tc.answers)
			can, why, err := gh.CanBypass(t.Context(), t.TempDir(), url, "main")
			if can != tc.can || !strings.Contains(why, tc.why) || (err != nil) != tc.err {
				t.Fatalf("got %v %q %v; want %v %q, error %v", can, why, err, tc.can, tc.why, tc.err)
			}
		})
	}
}

// The jq filters CanBypass hands gh, run on GitHub's documented response
// shapes, since fakeGH answers with their output.
func TestCanBypassFilters(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "gh")
	// Each call answers with the file named by its path, slashes as
	// underscores and no query, through the caller's own --jq filter, which
	// prints a string raw as gh does.
	write(t, bin, `#!/bin/sh
for a; do [ "${prev:-}" = --jq ] && f=$a; prev=$a; p=$a; done
p=$(echo "${p%%\?*}" | tr / _)
[ -f "`+dir+`/$p" ] || { echo "gh: Not Found (HTTP 404)" >&2; exit 1; }
exec jq -rc "$f" "`+dir+`/$p"
`)
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(path, body string) { write(t, filepath.Join(dir, strings.ReplaceAll(path, "/", "_")), body) }
	gh := GH{Bin: bin}
	check := func(wantCan bool, wantWhy string) {
		t.Helper()
		can, why, err := gh.CanBypass(t.Context(), dir, "https://github.com/o/r/pull/3", "main")
		if can != wantCan || !strings.Contains(why, wantWhy) || err != nil {
			t.Fatalf("got %v %q %v; want %v %q", can, why, err, wantCan, wantWhy)
		}
	}
	set("repos/o/r/rules/branches/main", `[{"type":"deletion","ruleset_id":7},{"type":"required_status_checks","ruleset_id":7}]`)
	set("repos/o/r/rulesets/7", `{"id":7,"current_user_can_bypass":"never"}`)
	set("repos/o/r/branches/main", `{"name":"main","protected":false}`)
	check(false, "1 ruleset(s)")
	set("repos/o/r/rulesets/7", `{"id":7,"current_user_can_bypass":"pull_requests_only"}`)
	check(true, `"pull_requests_only"`)
	set("repos/o/r/rules/branches/main", `[]`)
	set("repos/o/r/branches/main", `{"name":"main","protected":true}`)
	set("repos/o/r/branches/main/protection", `{"enforce_admins":{"enabled":true},"required_pull_request_reviews":`+
		`{"bypass_pull_request_allowances":{"users":[{"login":"a"}],"teams":[],"apps":[]}}}`)
	check(true, "skip its pull request rules")
	set("repos/o/r/branches/main/protection", `{"enforce_admins":{"enabled":true},"required_pull_request_reviews":{}}`)
	check(false, "0 ruleset(s)")
	set("repos/o/r/branches/main/protection", `{"enforce_admins":{"enabled":false}}`)
	check(true, "for admins")
	// A ruleset-only branch has no classic protection to read.
	set("repos/o/r/branches/main", `{"name":"main","protected":true,"protection":{"enabled":false}}`)
	check(false, "0 ruleset(s)")
}

// agent-kernel's main is guarded only by a ruleset: GitHub reads it
// protected with protection.enabled false, and its classic protection read
// is a 404, which must not hold the merge.
func TestCanBypassRulesetOnlyRecorded(t *testing.T) {
	gh, log, script := scriptedGH(t, "agent-kernel")
	const url = "https://github.com/venkatsowrirajan/agent-kernel/pull/211"
	const ruleset = "api repos/venkatsowrirajan/agent-kernel/rulesets/28354062?includes_parents=true"
	if can, _, err := gh.CanBypass(t.Context(), t.TempDir(), url, "main"); !can || err == nil {
		t.Fatalf("an unread ruleset passed: %v %v", can, err)
	}
	script.set(ruleset, `{"id":28354062,"name":"main","target":"branch","enforcement":"active","bypass_actors":[],`+
		`"current_user_can_bypass":"never","rules":[{"type":"deletion"},{"type":"non_fast_forward"}]}`)
	can, why, err := gh.CanBypass(t.Context(), t.TempDir(), url, "main")
	if can || err != nil || !strings.Contains(why, "1 ruleset(s) on main") {
		t.Fatalf("got %v %q %v", can, why, err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), "/protection") {
		t.Fatalf("read classic protection of a ruleset-only branch:\n%s", b)
	}
	script.set(ruleset, `{"id":28354062,"current_user_can_bypass":"always"}`)
	if can, _, err := gh.CanBypass(t.Context(), t.TempDir(), url, "main"); !can || err != nil {
		t.Fatalf("bypass ruleset: %v %v", can, err)
	}
}

func TestMergeCall(t *testing.T) {
	const url = "https://github.example/o/r/pull/12"
	for _, tc := range []struct {
		name, script string
		sha          string
		is           error
		err          string
	}{
		{name: "merged", script: `echo '{"sha":"m1","merged":true,"message":"Pull Request successfully merged"}'`, sha: "m1"},
		{name: "head moved", script: `echo 'gh: Head branch was modified. Review and try the merge again. (HTTP 409)' >&2; exit 1`,
			is: ErrMergeHeadMoved},
		{name: "not mergeable", script: `echo 'gh: Pull Request is not mergeable (HTTP 405)' >&2; exit 1`, is: ErrMergeRefused},
		{name: "invalid", script: `echo 'gh: Validation Failed (HTTP 422)' >&2; exit 1`, is: ErrMergeRefused},
		{name: "rate limit", script: `echo 'gh: API rate limit exceeded (HTTP 403)' >&2; exit 1`, is: ErrRateLimited},
		{name: "server error", script: `echo 'gh: Bad Gateway (HTTP 502)' >&2; exit 1`, err: "HTTP 502"},
		{name: "not confirmed", script: `echo '{"merged":false,"message":"odd"}'`, err: "did not confirm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "log")
			bin := filepath.Join(dir, "gh")
			write(t, bin, "#!/bin/sh\nfor a; do echo \"$a\"; done > "+log+"\n"+tc.script+"\n")
			if err := os.Chmod(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			sha, err := GH{Bin: bin}.Merge(t.Context(), dir, url, "abc123", "squash")
			b, _ := os.ReadFile(log)
			if want := "api\n--hostname\ngithub.example\n-X\nPUT\n-f\nsha=abc123\n-f\nmerge_method=squash\nrepos/o/r/pulls/12/merge\n"; string(b) != want {
				t.Fatalf("gh args:\n%s\nwant:\n%s", b, want)
			}
			switch {
			case tc.is != nil:
				if !errors.Is(err, tc.is) {
					t.Fatalf("got %q, %v; want %v", sha, err, tc.is)
				}
			case tc.err != "":
				if err == nil || !strings.Contains(err.Error(), tc.err) ||
					errors.Is(err, ErrMergeHeadMoved) || errors.Is(err, ErrMergeRefused) {
					t.Fatalf("got %q, %v; want an unknown outcome with %q", sha, err, tc.err)
				}
			default:
				if err != nil || sha != tc.sha {
					t.Fatalf("got %q, %v", sha, err)
				}
			}
		})
	}
}

// A merge that times out has an unknown outcome, not a refusal, so the
// caller reads the PR again and may retry.
func TestMergeTimeoutIsRetryable(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "gh")
	write(t, bin, "#!/bin/sh\necho 'gh: Pull Request is not mergeable (HTTP 405)' >&2\nexec sleep 30\n")
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := GH{Bin: bin}.Merge(ctx, dir, "https://github.com/o/r/pull/1", "abc", "squash")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrMergeRefused) || errors.Is(err, ErrMergeHeadMoved) {
		t.Fatalf("got %v", err)
	}
	if _, err := (GH{Bin: bin}).Merge(t.Context(), dir, "https://github.com/o/r/pull/1", "", "squash"); err == nil {
		t.Fatal("merged with no head to match")
	}
}

// demo/fake-gh answers the merge state, bypass and merge calls, so later
// kernel tests can drive a gated merge without GitHub.
func TestMergeWithFakeGH(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	f := newFixture(t)
	bin, err := filepath.Abs("../../demo/fake-gh")
	if err != nil {
		t.Fatal(err)
	}
	ghDir := filepath.Join(f.tmp, "gh")
	t.Setenv("FAKE_GH_DIR", ghDir)
	t.Setenv("FAKE_GH_REPO", "o/r")
	gh := GH{Bin: bin}
	ctx := t.Context()
	wt := f.worktree(t, "m")
	s := openStore(t)
	l := f.newLane(t, s, "m", wt)
	head := commit(t, wt, "m.txt", "m")
	d, err := Deliver(ctx, s, 1, l, gh, "")
	if err != nil || d.PRURL != "https://github.com/o/r/pull/1" {
		t.Fatalf("deliver: %+v %v", d, err)
	}

	for _, sub := range []string{"merge-state", "rulesets"} {
		if err := os.MkdirAll(filepath.Join(ghDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m, err := gh.MergeState(ctx, wt, d.PRURL)
	if err != nil || *m != (MergeState{State: "OPEN", Head: head, Base: "main", Status: "CLEAN", Mergeable: "MERGEABLE"}) {
		t.Fatalf("merge state %+v: %v", m, err)
	}
	for status, mergeable := range map[string]string{"BEHIND": "MERGEABLE", "BLOCKED": "MERGEABLE", "DIRTY": "CONFLICTING",
		"UNKNOWN": MergeUnknown} {
		write(t, filepath.Join(ghDir, "merge-state", "1"), status)
		if m, err := gh.MergeState(ctx, wt, d.PRURL); err != nil || m.Status != status || m.Mergeable != mergeable {
			t.Fatalf("%s: %+v %v", status, m, err)
		}
		if _, err := gh.Merge(ctx, wt, d.PRURL, head, "squash"); !errors.Is(err, ErrMergeRefused) {
			t.Fatalf("%s: merge %v", status, err)
		}
	}
	write(t, filepath.Join(ghDir, "merge-state", "1"), "CLEAN")

	if can, why, err := gh.CanBypass(ctx, wt, d.PRURL, "main"); can || err != nil {
		t.Fatalf("no rules: %v %q %v", can, why, err)
	}
	write(t, filepath.Join(ghDir, "rulesets", "28354062"), "never")
	if can, why, err := gh.CanBypass(ctx, wt, d.PRURL, "main"); can || err != nil || !strings.Contains(why, "1 ruleset(s)") {
		t.Fatalf("binding ruleset: %v %q %v", can, why, err)
	}
	// Required checks share the rules read and still see none.
	if st, err := gh.PRStatus(ctx, wt, d.PRURL); err != nil || !st.RequiredKnown || len(st.Required) != 0 {
		t.Fatalf("status %+v: %v", st, err)
	}
	write(t, filepath.Join(ghDir, "rulesets", "28354062"), "always")
	if can, _, err := gh.CanBypass(ctx, wt, d.PRURL, "main"); !can || err != nil {
		t.Fatalf("bypass ruleset: %v %v", can, err)
	}

	if _, err := gh.Merge(ctx, wt, d.PRURL, strings.Repeat("0", 40), "squash"); !errors.Is(err, ErrMergeHeadMoved) {
		t.Fatalf("stale sha: %v", err)
	}
	if sha, err := gh.Merge(ctx, wt, d.PRURL, head, "squash"); err != nil || len(sha) != 40 {
		t.Fatalf("merge: %q %v", sha, err)
	}
	if m, err := gh.MergeState(ctx, wt, d.PRURL); err != nil || m.State != "MERGED" {
		t.Fatalf("after merge %+v: %v", m, err)
	}
	if st, err := gh.PRStatus(ctx, wt, d.PRURL); err != nil || st.State != "MERGED" {
		t.Fatalf("status after merge %+v: %v", st, err)
	}
	if pr, err := gh.FindPR(ctx, wt, "ak/m"); err != nil || pr == nil || pr.State != "MERGED" {
		t.Fatalf("find after merge %+v: %v", pr, err)
	}
	if _, err := gh.Merge(ctx, wt, d.PRURL, head, "squash"); !errors.Is(err, ErrMergeRefused) {
		t.Fatalf("second merge: %v", err)
	}
}
