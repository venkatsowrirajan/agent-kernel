package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// With -open, ak dash hands the browser only a file path, never the token,
// prints no token when the browser opened, removes the
// redirect page when it stops before anyone logged in, and prints the
// address when the browser couldn't open.
func TestDashOpenCleansUpAndPrintsOnlyOnFailure(t *testing.T) {
	t.Setenv("AK_HOME", testenv.NewHome(t).Dir)
	paths := make(chan string, 1)
	var out strings.Builder
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runDash(ctx, []string{"-open"}, func(a []string) error {
			if strings.Contains(strings.Join(a, " "), "/login?t=") {
				t.Errorf("argv %q carries the token", a)
			}
			paths <- a[len(a)-1]
			return nil
		}, &out)
	}()
	var path string
	select {
	case path = <-paths:
	case <-time.After(10 * time.Second):
		t.Fatal("ak dash -open never launched a browser")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("redirect page: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("redirect page outlived ak dash: %v", err)
	}
	if strings.Contains(out.String(), "/login?t=") {
		t.Fatalf("printed the token although the browser opened:\n%s", out.String())
	}

	var out2 strings.Builder
	ctx2, cancel2 := context.WithCancel(t.Context())
	cancel2()
	if err := runDash(ctx2, []string{"-open"}, func([]string) error { return errors.New("no browser") }, &out2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), "/login?t=") {
		t.Fatalf("didn't print the address when the browser failed:\n%s", out2.String())
	}
}

// An opener that exits nonzero, as xdg-open does with no display, is a
// failure, so ak dash prints the address. One still running after the grace
// period handed off to a browser.
func TestLaunchFailsOnNonzeroExit(t *testing.T) {
	defer func(g time.Duration) { launchGrace = g }(launchGrace)
	launchGrace = 200 * time.Millisecond
	if err := launch([]string{"false"}); err == nil {
		t.Error("an opener that exited 1 counted as a browser")
	}
	if err := launch([]string{"no-such-opener-ak"}); err == nil {
		t.Error("a missing opener counted as a browser")
	}
	if err := launch([]string{"true"}); err != nil {
		t.Error(err)
	}
	if err := launch([]string{"sleep", "5"}); err != nil {
		t.Errorf("an opener still running after the grace period: %v", err)
	}
}

// ak dash reads the home's ak.db, and a commit there reaches an open page:
// /stream sends a new generation and the page refetched then shows it.
func TestDashFollowsCommits(t *testing.T) {
	h := testenv.NewHome(t)
	t.Setenv("AK_HOME", h.Dir)
	h.CheckDB(t, supervisor.DBPath(home()))
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := store.Open(h.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ask := func(id string) {
		t.Helper()
		if err := store.InsertLane(w.DB, &store.Lane{ID: id, Pack: "dev", Title: id, Task: "t", Repo: "/r",
			BaseBranch: "main", Branch: "ak/" + id, WorktreeState: "none", State: string(lane.Parked),
			ParkedReason: lane.ReasonDecision, CreatedAt: 1, UpdatedAt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := store.InsertDecision(w.DB, &store.Decision{LaneID: id, Question: "which?", CreatedAt: 2}); err != nil {
			t.Fatal(err)
		}
	}
	ask("one")

	var out syncBuf
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runDash(ctx, nil, nil, &out) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	login := regexp.MustCompile(`http://\S+/login\?t=\w+`)
	var url string
	for end := time.Now().Add(10 * time.Second); url == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		url = login.FindString(out.String())
	}
	if url == "" {
		t.Fatalf("ak dash printed no login URL:\n%s", out.String())
	}
	base := strings.TrimSuffix(url, url[strings.Index(url, "/login"):])
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	get := func(path string) string {
		t.Helper()
		resp, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		if _, err := bufio.NewReader(resp.Body).WriteTo(&b); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %v", path, resp.StatusCode, err)
		}
		return b.String()
	}
	get(url[len(base):])
	waitFor := func(want string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if strings.Contains(get("/"), want) {
				return
			}
		}
		t.Fatalf("the page never said %q:\n%s", want, get("/"))
	}
	waitFor(`<span class="count">1<span class="sr"> blocking a lane`)

	sctx, scancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer scancel()
	sreq, _ := http.NewRequestWithContext(sctx, "GET", base+"/stream", nil)
	resp, err := c.Do(sreq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	ev := bufio.NewScanner(resp.Body)
	next := func() string {
		t.Helper()
		for ev.Scan() {
			if l := ev.Text(); strings.HasPrefix(l, "data: ") {
				return l
			}
		}
		t.Fatalf("stream ended: %v", ev.Err())
		return ""
	}
	first := next()
	ask("two")
	if got := next(); got == first {
		t.Fatalf("stream repeated %q", got)
	}
	waitFor(`<span class="count">2<span class="sr"> blocking a lane`)
}

// A memory action refuses a database of another schema generation before
// opening it for writing, so it never migrates the supervisor's ak.db.
func TestDashWriteChecksSchemaFirst(t *testing.T) {
	path := t.TempDir() + "/ak.db"
	s, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	older := fmt.Sprint(store.SchemaGen - 1)
	err = store.SetMeta(s.DB, store.SchemaGenMeta, older)
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	ws := &dashStore{path: path}
	defer ws.Close()
	ran := false
	err = ws.write(func(*sql.Tx) error { ran = true; return nil })
	var gen *store.SchemaGenError
	if !errors.As(err, &gen) || ran {
		t.Fatalf("a write on an older database: ran=%v, %v", ran, err)
	}
	p, err := store.OpenPeek(path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if v, _, err := store.MetaValue(p.DB, store.SchemaGenMeta); err != nil || v != older {
		t.Fatalf("the stamp is %q, %v; want %s left alone", v, err, older)
	}
}

// The dash keeps one write handle for its actions, and a newer ak that
// upgrades ak.db under it makes the next action refuse, so an old dash
// never writes a newer schema. Once closed, it refuses every action.
func TestDashStoreReusedChecksSchema(t *testing.T) {
	path := t.TempDir() + "/ak.db"
	w, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ws := &dashStore{path: path}
	defer ws.Close()
	var first *store.Store
	for i := range 2 {
		if err := ws.do(func(s *store.Store) error {
			if first == nil {
				first = s
			} else if s != first {
				t.Errorf("action %d opened another handle", i)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetMeta(w.DB, store.SchemaGenMeta, fmt.Sprint(store.SchemaGen+1)); err != nil {
		t.Fatal(err)
	}
	ran := false
	err = ws.write(func(*sql.Tx) error { ran = true; return nil })
	var gen *store.SchemaGenError
	if !errors.As(err, &gen) || ran {
		t.Fatalf("a write after a newer ak upgraded ak.db: ran=%v, %v", ran, err)
	}
	if err := ws.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ws.write(func(*sql.Tx) error { ran = true; return nil }); err == nil || ran {
		t.Fatalf("a write after Close: ran=%v, %v", ran, err)
	}
}

// Setting away from the page records the words verbatim with the session
// dash and starts no supervisor, and coming back returns the brief.
func TestDashSetModeStartsNoSupervisor(t *testing.T) {
	h := testenv.NewHome(t).Dir
	if err := os.MkdirAll(h, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(supervisor.DBPath(h))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	ws := &dashStore{path: supervisor.DBPath(h)}
	defer ws.Close()
	words := "Retry flaky tests once.\n  Hold the rest. "
	if b, err := dashSetMode(ws, h, "away", words, "", ""); err != nil || b != nil {
		t.Fatalf("away: %v, %v", b, err)
	}
	if o := captain.Leader(h); o != nil {
		t.Fatalf("setting away started a supervisor: %+v", o)
	}
	p := readPresence(t, h)
	if p.Mode != store.Away || p.Instructions != words || p.Session != "dash" {
		t.Fatalf("presence: %+v", p)
	}
	if _, err := dashSetMode(ws, h, "away", "", "18:00", ""); err == nil || !strings.Contains(err.Error(), "RFC 3339") {
		t.Fatalf("bad time: %v", err)
	}
	b, err := dashSetMode(ws, h, "present", "", "", "")
	if err != nil || b == nil {
		t.Fatalf("back: %v, %v", b, err)
	}
	if o := captain.Leader(h); o != nil {
		t.Fatalf("coming back started a supervisor: %+v", o)
	}
	if p := readPresence(t, h); p.Mode != store.Present {
		t.Fatalf("presence: %+v", p)
	}
}

func readPresence(t *testing.T, h string) store.Presence {
	t.Helper()
	s, err := store.OpenPeek(supervisor.DBPath(h))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := store.GetPresence(s.DB, 0)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// With no -addr, ak dash serves on its fixed default port, falls back to a
// free one when something else holds it and says so, and an explicit -addr
// is used as given, with no fallback.
func TestDashDefaultAddr(t *testing.T) {
	t.Setenv("AK_HOME", testenv.NewHome(t).Dir)
	serve := func(args ...string) (string, error) {
		t.Helper()
		var out syncBuf
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runDash(ctx, args, nil, &out) }()
		login := regexp.MustCompile(`http://(\S+)/login\?t=\w+`)
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if m := login.FindStringSubmatch(out.String()); m != nil {
				cancel()
				return m[1] + "\n" + out.String(), <-done
			}
			select {
			case err := <-done:
				cancel()
				return out.String(), err
			default:
			}
		}
		cancel()
		t.Fatalf("ak dash printed no login URL:\n%s", out.String())
		return "", nil
	}
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	// The default port, free: a port of this test's own, freed for it.
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dashAddr := free.Addr().String()
	free.Close()
	t.Setenv("AK_DASH_ADDR", dashAddr)
	if out, err := serve(); err != nil || !strings.HasPrefix(out, dashAddr+"\n") || strings.Contains(out, "free port") {
		t.Fatalf("default port %s: %v\n%s", dashAddr, err, out)
	}

	// The default port, held: a free port instead, and the log says why.
	dashAddr = held.Addr().String()
	t.Setenv("AK_DASH_ADDR", dashAddr)
	out, err := serve()
	if err != nil || strings.HasPrefix(out, dashAddr+"\n") ||
		!strings.Contains(out, "can't serve on "+dashAddr) || !strings.Contains(out, "serving on a free port instead") {
		t.Fatalf("default port held: %v\n%s", err, out)
	}

	// An explicit -addr that's held fails, with no fallback.
	if out, err := serve("-addr", held.Addr().String()); err == nil {
		t.Fatalf("-addr on a held port served:\n%s", out)
	}
	// An explicit free -addr is used as given.
	if out, err := serve("-addr", "127.0.0.1:0"); err != nil || strings.HasPrefix(out, dashAddr+"\n") {
		t.Fatalf("-addr 127.0.0.1:0: %v\n%s", err, out)
	}
}

// Dash actions share the handle without waiting on each other, so one
// slow action, like a submit waiting on gh, doesn't stall the rest.
func TestDashStoreRunsActionsAtOnce(t *testing.T) {
	path := t.TempDir() + "/ak.db"
	w, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	ws := &dashStore{path: path}
	defer ws.Close()
	if err := ws.do(func(*store.Store) error { return nil }); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	slow := make(chan error, 1)
	go func() {
		slow <- ws.do(func(*store.Store) error { close(started); <-release; return nil })
	}()
	<-started
	fast := make(chan error, 1)
	go func() { fast <- ws.do(func(*store.Store) error { return nil }) }()
	select {
	case err := <-fast:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("an action waited for a slow one to end")
		close(release)
		<-fast
		return
	}
	close(release)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
}
