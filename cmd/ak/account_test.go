package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/stub"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/worker"
)

// TestAccountTokenStaysOutOfWorkers runs a pr lane on a repo with a GitHub
// account. The kernel opens the PR with the account's token, and the token
// never reaches the worker's environment, brief or run files, nor ak.db or
// the supervisor's log.
func TestAccountTokenStaysOutOfWorkers(t *testing.T) { accountLane(t, false) }

// TestWorkspaceAccountLane runs a pr lane on a repo with no account of its
// own, homed in a workspace that sets one for github.com. The kernel opens,
// follows and reads the PR with the workspace login's token, never switches
// gh's active account, and keeps the token from the worker.
func TestWorkspaceAccountLane(t *testing.T) { accountLane(t, true) }

// accountLane runs a pr lane as account alice, set on the repo or, with
// inWorkspace, on the workspace the repo is homed in, which also follows the
// PR.
func accountLane(t *testing.T, inWorkspace bool) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	for k, v := range map[string]string{"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "ak test", "GIT_COMMITTER_NAME": "ak test",
		"GIT_AUTHOR_EMAIL": "ak@example.invalid", "GIT_COMMITTER_EMAIL": "ak@example.invalid"} {
		t.Setenv(k, v)
	}
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	origin, repo, home := filepath.Join(tmp, "origin.git"), filepath.Join(tmp, "repo"), filepath.Join(tmp, "home")
	run("init", "-q", "--bare", "-b", "main", origin)
	run("clone", "-q", origin, repo)
	os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644)
	run("-C", repo, "add", ".")
	run("-C", repo, "commit", "-qm", "init")
	run("-C", repo, "push", "-q", "origin", "HEAD:main")
	run("-C", repo, "remote", "set-head", "origin", "main")

	const token = "gho_accountTokenSentinel0123456789"
	ghDir := filepath.Join(tmp, "gh")
	os.MkdirAll(filepath.Join(ghDir, "accounts"), 0o700)
	os.WriteFile(filepath.Join(ghDir, "accounts", "alice"), []byte(token+"\n"), 0o600)
	t.Setenv("FAKE_GH_DIR", ghDir)
	if inWorkspace {
		t.Setenv("FAKE_GH_REPO", "ak-test/ws")
	}
	fakeGH, _ := filepath.Abs("../../demo/fake-gh")

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	ad := &stub.Adapter{Capability: adapter.Caps{HookLiveness: true, CanResume: true}}
	sv, err := supervisor.Open(supervisor.Config{Home: home, AKBin: "/bin/false", Adapter: ad,
		Forge: devlane.GH{Bin: fakeGH}, Log: log.New(lockedWriter{&logMu, &logBuf}, "", 0), Backend: "stub",
		ExitTimeout: 3 * time.Second, CheckAccount: func(store.Q, supervisor.Command) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	var ws int64
	if inWorkspace {
		w := &store.Workspace{Name: "work", Accounts: map[string]string{"github.com": "alice"}}
		if err := store.AddWorkspace(sv.S.DB, home, w); err != nil {
			t.Fatal(err)
		}
		ws = w.ID
	}
	if err := store.InsertRepo(sv.S.DB, &store.Repo{Name: "repo", Path: repo, Origin: origin,
		WorkspaceID: ws}); err != nil {
		t.Fatal(err)
	}
	if !inWorkspace {
		if _, err := devlane.UpdateRepoConfig(sv.S, 1, repo, func(rc *devlane.RepoConfig) {
			rc.Account, rc.NoFollow = "alice", true
		}); err != nil {
			t.Fatal(err)
		}
	}
	devlane.UseAccounts(sv.S.DB, fakeGH)
	t.Cleanup(func() { devlane.UseAccounts(nil, "") })

	var seen []string // what a worker could see, gathered while it runs
	var seenMu sync.Mutex
	var workerLogin string // what the worker's own gh api user says
	ad.Behave = func(r *stub.Run) {
		seenMu.Lock()
		defer seenMu.Unlock()
		// The worker finds gh on its PATH, which only its command's
		// environment changes.
		if r.Spec.GHShim == "" {
			t.Error("the lane's run has no gh shim")
		} else {
			gh := exec.Command("sh", "-c", "gh api user --jq .login")
			gh.Env = append(os.Environ(), "PATH="+r.Spec.GHShim+":"+os.Getenv("PATH"))
			out, err := gh.CombinedOutput()
			if err != nil {
				t.Errorf("the worker's gh: %v\n%s", err, out)
			}
			workerLogin = strings.TrimSpace(string(out))
		}
		seen = append(seen, strings.Join(os.Environ(), "\n"), fmt.Sprintf("%+v", r.Spec))
		filepath.WalkDir(r.Spec.RunDir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				b, _ := os.ReadFile(p)
				seen = append(seen, p+":\n"+string(b))
			}
			return nil
		})
		os.WriteFile(filepath.Join(r.Spec.Worktree, "hello.txt"), []byte("hi\n"), 0o644)
		exec.Command("git", "-C", r.Spec.Worktree, "add", ".").Run()
		exec.Command("git", "-C", r.Spec.Worktree, "commit", "-qm", "add hello.txt").Run()
		title, body := "Add the greeting", "Add hello.txt with the greeting."
		if _, err := worker.Declare(sv.S, time.Now().Unix(), r.Spec.Token,
			worker.Declaration{Kind: worker.Complete, Note: "added", PRTitle: &title, PRBody: &body}); err != nil {
			t.Errorf("complete: %v", err)
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sv.Run(ctx, 50*time.Millisecond); close(done) }()
	t.Cleanup(func() {
		stop()
		<-done
		sv.Close()
	})

	env := []string{"AK_HOME=" + home}
	// Submitted past the account check, here and in the supervisor, which
	// a local origin fails: TestSubmitChecksAccount covers that.
	id, _, err := supervisor.Submit(sv.S, time.Now().Unix(), fakeGH, supervisor.Command{Repo: "repo", Task: "add hello.txt",
		NoChecks: true, Review: supervisor.ReviewOff})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		l, _ := store.GetLane(sv.S.DB, id)
		if l != nil && l.PRURL != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no PR: %+v", l)
		}
	}
	tokens, _ := os.ReadFile(filepath.Join(ghDir, "tokens.log"))
	if !strings.Contains(string(tokens), token+" pr create --base main --head ak/"+id) {
		t.Fatalf("the PR was not opened as the account:\n%s", tokens)
	}
	want := "account   alice (github)"
	if inWorkspace {
		want = "account   alice (github, from workspace work)"
		// Following reads the PR's state through gh api, as alice too.
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			tokens, _ = os.ReadFile(filepath.Join(ghDir, "tokens.log"))
			if strings.Contains(string(tokens), token+" api") && strings.Contains(string(tokens), "ak-test/ws") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the PR was not followed as the account:\n%s", tokens)
			}
		}
		// Following goes on making calls, and fake-gh logs a call before
		// its token. So take the calls first, then give each call's token
		// line a moment to land.
		calls, _ := os.ReadFile(filepath.Join(ghDir, "calls.log"))
		var reads []string
		for _, line := range strings.Split(string(calls), "\n") {
			if strings.HasPrefix(line, "api") && strings.Contains(line, "ak-test/ws") {
				reads = append(reads, line)
			}
			if strings.HasPrefix(line, "auth switch") {
				t.Errorf("gh's active account was switched: %s", line)
			}
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			tokens, _ = os.ReadFile(filepath.Join(ghDir, "tokens.log"))
			var untokened []string
			for _, line := range reads {
				if !strings.Contains(string(tokens), token+" "+line) {
					untokened = append(untokened, line)
				}
			}
			if len(untokened) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("PR reads ran as gh's active account:\n%s", strings.Join(untokened, "\n"))
				break
			}
		}
	}
	out, _, _ := ak(t, env, "", "show", id)
	if !strings.Contains(out, want) {
		t.Fatalf("show does not name the account:\n%s", out)
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	if len(seen) == 0 {
		t.Fatal("the worker never ran")
	}
	if workerLogin != "alice" {
		t.Errorf("the worker's gh api user says %q, want alice", workerLogin)
	}
	logMu.Lock()
	seen = append(seen, out, logBuf.String())
	logMu.Unlock()
	filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(p)
			seen = append(seen, p+":\n"+string(b))
		}
		return nil
	})
	for _, s := range seen {
		if strings.Contains(s, token) {
			t.Fatalf("the token leaked into:\n%s", s)
		}
	}
}

// TestSubmitChecksAccount: ak submit refuses a pr or push lane whose
// repo's account has no gh login or can't push, as submit_task does, and
// queues nothing.
func TestSubmitChecksAccount(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, home := filepath.Join(tmp, "repo"), filepath.Join(tmp, "home")
	for _, args := range [][]string{{"init", "-q", "-b", "main", repo},
		{"-C", repo, "remote", "add", "origin", "https://github.com/o/r.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	ghDir := filepath.Join(tmp, "gh")
	os.MkdirAll(filepath.Join(ghDir, "accounts"), 0o700)
	os.MkdirAll(filepath.Join(ghDir, "push"), 0o700)
	os.WriteFile(filepath.Join(ghDir, "accounts", "carol"), []byte("tok-carol\n"), 0o600)
	fakeGH, _ := filepath.Abs("../../demo/fake-gh")
	os.MkdirAll(home, 0o700)
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := store.InsertRepo(s.DB, &store.Repo{Name: "repo", Path: repo, Origin: "https://github.com/o/r.git"}); err != nil {
		t.Fatal(err)
	}
	account := func(a string) {
		t.Helper()
		if _, err := devlane.UpdateRepoConfig(s, 1, repo, func(rc *devlane.RepoConfig) { rc.Account = a }); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"AK_HOME=" + home, "AK_GH=" + fakeGH, "FAKE_GH_DIR=" + ghDir}
	events := func() (n int) {
		t.Helper()
		if err := s.DB.QueryRow(`SELECT count(*) FROM events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, c := range []struct{ account, want string }{
		{"bob", "no gh login for account bob"},
		{"carol", "account carol cannot push to o/r"},
	} {
		account(c.account)
		for _, delivery := range []string{"pr", "push"} {
			before := events()
			_, stderr, code := ak(t, env, "", "submit", "-repo", "repo", "-deliver", delivery, "x")
			if code == 0 || !strings.Contains(stderr, "not submitted") || !strings.Contains(stderr, c.want) {
				t.Fatalf("%s, %s: code %d %s", c.account, delivery, code, stderr)
			}
			if events() != before {
				t.Fatalf("%s, %s: an event was queued", c.account, delivery)
			}
		}
	}
	// A local lane pushes nothing, and one that can push is let through.
	if _, stderr, code := ak(t, env, "", "submit", "-repo", "repo", "-deliver", "local", "x"); code != 0 {
		t.Fatalf("local: code %d %s", code, stderr)
	}
	os.WriteFile(filepath.Join(ghDir, "push", "tok-carol"), nil, 0o600)
	for _, delivery := range []string{"pr", "push"} {
		if _, stderr, code := ak(t, env, "", "submit", "-repo", "repo", "-deliver", delivery, "x"); code != 0 {
			t.Fatalf("%s with push access: code %d %s", delivery, code, stderr)
		}
	}
	t.Run("configured gh for aliases", func(t *testing.T) {
		const a, b = "github.com/o/r", "github.com/o/renamed"
		if err := s.Tx(func(tx *sql.Tx) error { return memory.Rekey(tx, a, b, "42") }); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ghDir, "ids", "o"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ghDir, "ids", "o", "r"), []byte("99"), 0o600); err != nil {
			t.Fatal(err)
		}
		plainGH := t.TempDir()
		if err := os.Symlink("/bin/false", filepath.Join(plainGH, "gh")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", plainGH+string(os.PathListSeparator)+os.Getenv("PATH"))
		if _, stderr, code := ak(t, env, "", "submit", "-repo", "repo", "-deliver", "local", "new task"); code != 0 {
			t.Fatalf("configured gh ignored: code %d %s", code, stderr)
		}
		if key, err := store.MemoryRepo(s.DB, a); err != nil || key != a {
			t.Fatalf("submit did not expire the reused name: %q, %v", key, err)
		}
	})
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// ak repo add clones an origin added with an account through AK_GH's gh.
func TestRepoAddCloneUsesAKGH(t *testing.T) {
	tmp, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	home, ghDir := filepath.Join(tmp, "home"), filepath.Join(tmp, "gh")
	os.MkdirAll(filepath.Join(ghDir, "accounts"), 0o700)
	os.MkdirAll(home, 0o700)
	fakeGH, _ := filepath.Abs("../../demo/fake-gh")
	env := []string{"AK_HOME=" + home, "AK_GH=" + fakeGH, "FAKE_GH_DIR=" + ghDir}
	_, stderr, code := ak(t, env, "", "repo", "add", "-origin", "https://127.0.0.1:1/o/r.git", "-account", "bob")
	if code == 0 || !strings.Contains(stderr, "no gh login for account bob") {
		t.Fatalf("code %d %s", code, stderr)
	}
	if calls, _ := os.ReadFile(filepath.Join(ghDir, "calls.log")); !strings.Contains(string(calls), "auth token") {
		t.Fatalf("AK_GH not asked for bob's token: %q", calls)
	}
}
