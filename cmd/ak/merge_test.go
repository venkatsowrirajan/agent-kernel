package main

import (
	"os"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

func TestRepoMerge(t *testing.T) {
	h := testenv.NewHome(t)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "ak", Path: "/src/ak", Origin: "git@github.com:o/ak.git"}); err != nil {
		t.Fatal(err)
	}
	env := []string{h.Env(), "AK_TOKEN="}
	run := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := ak(t, env, "", args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("ak %v: code %d, want %q\n%s%s", args, code, want, out, stderr)
		}
	}
	fails := func(want string, env []string, args ...string) {
		t.Helper()
		out, stderr, code := ak(t, env, "", args...)
		if code == 0 || !strings.Contains(stderr, want) {
			t.Fatalf("ak %v: code %d, want %q on stderr\n%s%s", args, code, want, out, stderr)
		}
	}
	run("has no merge grant, so merging is off", "repo", "merge", "-name", "ak")
	run("none, so merging is off everywhere", "merge", "list")

	worker := []string{h.Env(), "AK_TOKEN=" + testenv.Token(t)}
	fails("AK_TOKEN is set", worker, "repo", "merge", "-name", "ak", "-mode", "on")
	fails("AK_TOKEN is set", worker, "merge", "resume")
	fails("want off, shadow or on", env, "repo", "merge", "-name", "ak", "-mode", "yes")
	fails(`no repo named "nope"`, env, "repo", "merge", "-name", "nope", "-mode", "on")
	if gs, err := store.GrantHistory(s.DB, ""); err != nil || len(gs) != 0 {
		t.Fatalf("refused commands wrote grants: %+v %v", gs, err)
	}

	run("merging is shadow for ak (grant 1)", "repo", "merge", "-name", "ak", "-mode", "shadow", "-note", "trial")
	run("merging is on for ak (grant 2)", "repo", "merge", "-name", "ak", "-mode", "on")
	g, _, err := store.LatestGrant(s.DB, "ak")
	if err != nil || g.Effective() != store.MergeOn || g.Origin != "github.com/o/ak" || g.SetBy != "cli" {
		t.Fatalf("grant %+v %v", g, err)
	}
	log, err := store.AuditLog(s.DB, "", 10)
	if err != nil || len(log) != 2 || log[0].Action != "merge_grant" || !strings.HasPrefix(log[0].Detail, "grant 2:") {
		t.Fatalf("audit %+v %v", log, err)
	}
	out, _, _ := ak(t, env, "", "repo", "merge", "-name", "ak")
	if i, j := strings.Index(out, "grant 2"), strings.Index(out, "grant 1"); i < 0 || j < i || !strings.Contains(out, "trial") {
		t.Fatalf("history, newest first:\n%s", out)
	}
	run("ak  on  grant 2", "merge", "list")

	// A grant written around ak repo merge has no audit row and reads as off.
	if _, err := s.DB.Exec(`INSERT INTO merge_grants (repo, mode, set_by, at) VALUES ('ak', 'on', 'cli', 1)`); err != nil {
		t.Fatal(err)
	}
	run("the kernel reads it as off", "merge", "list", "-repo", "ak")

	// Anyone may pause. A worker run can't resume.
	if _, stderr, code := ak(t, worker, "", "merge", "pause"); code != 0 {
		t.Fatalf("worker pause: %d %s", code, stderr)
	}
	run("merges are paused in every repo since", "merge", "list")
	run("merges aren't paused", "merge", "resume")

	m := &store.Merge{LaneID: "l1", Repo: "github.com/o/ak", PR: 7, PRURL: "https://github.com/o/ak/pull/7",
		Head: "0123456789abcdef", BaseBranch: "main", Method: "squash", GrantID: 2, State: "shadow", CreatedAt: 5}
	if err := store.InsertMerge(s.DB, m); err != nil {
		t.Fatal(err)
	}
	run("0123456789ab  https://github.com/o/ak/pull/7", "merge", "list", "-repo", "ak")
	run("pr      https://github.com/o/ak/pull/7", "merge", "show", "1")
	fails("no merge record 9", env, "merge", "show", "9")
	fails("bad ak merge command", env, "merge", "show")
}
