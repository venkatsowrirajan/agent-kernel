package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/schedule"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// scheduleRepo is a git checkout with a local origin, for schedules, which
// need a readable repo when made.
func scheduleRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	repo, origin := filepath.Join(dir, "repo"), filepath.Join(dir, "origin.git")
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", origin}, {"init", "-q", "-b", "main", repo},
		{"-C", repo, "remote", "add", "origin", origin},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return repo
}

var scheduleID = regexp.MustCompile(`schedule (\d+)`)

// ak submit -every makes a schedule once per key, and ak schedule lists,
// pauses, resumes and removes it, each with an audit row. A worker can do
// none of it.
func TestScheduleCLI(t *testing.T) {
	home := t.TempDir()
	repo := scheduleRepo(t)
	env := []string{"AK_HOME=" + home, "AK_TOKEN=", "TZ=America/Los_Angeles", "AK_GH=/bin/false"}
	submit := func(extra ...string) string {
		t.Helper()
		args := append([]string{"submit", "-repo", repo, "-kind", "report"}, extra...)
		out, stderr, code := ak(t, env, "", append(args, "summarize yesterday's merges")...)
		if code != 0 {
			t.Fatalf("%v: code %d, stderr %q", extra, code, stderr)
		}
		return out
	}
	out := submit("-every", "weekdays 08:00", "-name", "digest", "-key", "k1")
	m := scheduleID.FindStringSubmatch(out)
	if m == nil || !strings.HasPrefix(out, "schedule ") ||
		!strings.Contains(out, `"digest": active, weekdays 08:00 in America/Los_Angeles, next run 20`) ||
		!regexp.MustCompile(`next run \d{4}-\d\d-\d\d 08:00 P[SD]T, last lane none yet`).MatchString(out) {
		t.Fatalf("submit -every:\n%s", out)
	}
	id := m[1]
	again := submit("-every", "weekdays 08:00", "-name", "digest", "-key", "k1")
	if !strings.Contains(again, `a schedule with key "k1" already exists`) || scheduleID.FindStringSubmatch(again)[1] != id {
		t.Fatalf("submit -every again:\n%s", again)
	}
	once := submit("-at", "2h")
	if !strings.Contains(once, ": active, at ") {
		t.Fatalf("submit -at:\n%s", once)
	}

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"submit", "-repo", repo, "-every", "10m", "x"}, "too often"},
		{[]string{"submit", "-repo", repo, "-every", "daily 08:00", "-at", "1h", "x"}, "not both"},
		{[]string{"submit", "-repo", repo, "-key", "k", "x"}, "-key go with -every or -at"},
		{[]string{"schedule", "pause", "99"}, "no schedule 99"},
		{[]string{"schedule", "resume", id}, "can't be set active"},
		{[]string{"schedule", "drop", id}, "unknown schedule command"},
	} {
		if _, stderr, code := ak(t, env, "", c.args...); code == 0 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: code %d, stderr %q; want %q", c.args, code, stderr, c.want)
		}
	}

	worker := append(env, "AK_TOKEN=tok")
	for _, args := range [][]string{{"submit", "-repo", repo, "-every", "daily 08:00", "x"}, {"schedule", "pause", id}} {
		if _, stderr, code := ak(t, worker, "", args...); code == 0 || !strings.Contains(stderr, "this is a worker run") {
			t.Errorf("worker %v: code %d, stderr %q", args, code, stderr)
		}
	}

	set := func(action, want string) {
		t.Helper()
		out, stderr, code := ak(t, env, "", "schedule", action, id)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("schedule %s: code %d, stderr %q\n%s", action, code, stderr, out)
		}
	}
	set("pause", `"digest": paused, weekdays 08:00 in America/Los_Angeles, next run none`)
	before := time.Now().Unix()
	set("resume", `"digest": active`)
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := int64(0)
	fmt.Sscan(id, &n)
	got, err := store.GetSchedule(s.DB, n)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := schedule.Parse(got.Spec, got.TZ, got.Anchor)
	if got.NextAt != w.Next(before) {
		t.Errorf("resume set next_at %d, want the first slot after now, %d", got.NextAt, w.Next(before))
	}
	set("remove", `"digest": removed`)

	out, _, code := ak(t, env, "", "schedule", "list")
	if code != 0 || strings.Contains(out, "digest") || strings.Count(out, "\n") != 1 {
		t.Fatalf("schedule list shows the removed one, or not the other:\n%s", out)
	}
	if out, _, _ = ak(t, env, "", "schedule", "list", "-all"); !strings.Contains(out, `"digest": removed`) {
		t.Fatalf("schedule list -all:\n%s", out)
	}
	ss, err := store.ListSchedules(s.DB)
	if err != nil || len(ss) != 2 || ss[0].CreatedBy != "cli" {
		t.Fatalf("schedules %+v, %v", ss, err)
	}
	for _, action := range []string{supervisor.AuditSchedulePause, supervisor.AuditScheduleResume, supervisor.AuditScheduleRemove} {
		rows, err := store.AuditSince(s.DB, 0, action)
		if err != nil || len(rows) != 1 || rows[0].Actor != "cli" || rows[0].Before != id {
			t.Errorf("%s audit: %+v, %v", action, rows, err)
		}
	}
}
