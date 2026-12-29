package main

import (
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/captain"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

// ak dash runs one detached dash per home. A second ak dash or ak dash
// login gets a fresh login address from it, restart keeps its address, and
// stop ends it.
func TestDashService(t *testing.T) {
	h := testenv.NewHome(t)
	t.Setenv("AK_HOME", h.Dir)
	t.Setenv("AK_TEST_MAIN", "1") // the starter runs this test binary as ak
	d := captain.DashStarter{Home: h.Dir, Bin: os.Args[0]}
	t.Cleanup(func() { d.Stop(time.Second) })

	run := func(sub string, args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := dashControl(sub, args, d, nil, &out); err != nil {
			t.Fatalf("ak dash %s: %v\n%s", sub, err, out.String())
		}
		return out.String()
	}
	loginRE := regexp.MustCompile(`http://(127\.0\.0\.1:\d+)/login\?t=\w+`)
	login := func(out string) string {
		t.Helper()
		m := loginRE.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no login address:\n%s", out)
		}
		resp, err := http.Get(m[0])
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login with %s: %d", m[0], resp.StatusCode)
		}
		return m[1]
	}
	running := func() captain.Dash {
		t.Helper()
		r, err := d.Running()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	if out := run("status"); !strings.Contains(out, "not serving") {
		t.Fatalf("status before: %s", out)
	}
	var out strings.Builder
	if err := dashControl("login", nil, d, nil, &out); err == nil || !strings.Contains(err.Error(), "not serving") {
		t.Fatalf("login with none serving: %v", err)
	}

	out1 := run("")
	first := running()
	addr := login(out1)
	if first.PID == 0 || first.Addr != addr || !strings.Contains(out1, "started on "+addr) {
		t.Fatalf("first: %+v\n%s", first, out1)
	}
	out2 := run("")
	if strings.Contains(out2, "started") || running() != first || login(out2) != addr {
		t.Fatalf("second ak dash started another: %+v\n%s", running(), out2)
	}
	if login(run("login")) != addr {
		t.Fatal("login named another address")
	}
	if out := run("status"); !strings.Contains(out, addr) || !strings.Contains(out, "pid") {
		t.Fatalf("status: %s", out)
	}

	out3 := run("restart")
	second := running()
	if second.PID == first.PID || second.Addr != addr || login(out3) != addr {
		t.Fatalf("restart: %+v, was %+v\n%s", second, first, out3)
	}
	if proc.Alive(first.PID, first.Start) {
		t.Fatal("restart left the old dash running")
	}

	if out := run("stop"); !strings.Contains(out, "stopped") {
		t.Fatalf("stop: %s", out)
	}
	if proc.Alive(second.PID, second.Start) || running().PID != 0 {
		t.Fatal("stop left the dash running")
	}
	if out := run("stop"); !strings.Contains(out, "not serving") {
		t.Fatalf("second stop: %s", out)
	}
}

// A fresh ak dash whose default port something else holds starts on a free
// port and says so, rather than failing.
func TestDashServiceFallsBack(t *testing.T) {
	h := testenv.NewHome(t)
	t.Setenv("AK_HOME", h.Dir)
	t.Setenv("AK_TEST_MAIN", "1")
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	defer func(a string) { dashAddr = a }(dashAddr)
	dashAddr = held.Addr().String()
	t.Setenv("AK_TEST_DASH_ADDR", dashAddr) // the dash this starts tries it first
	d := captain.DashStarter{Home: h.Dir, Bin: os.Args[0]}
	t.Cleanup(func() { d.Stop(time.Second) })

	var out strings.Builder
	if err := dashControl("", nil, d, nil, &out); err != nil {
		t.Fatalf("ak dash: %v\n%s", err, out.String())
	}
	r, err := d.Running()
	if err != nil {
		t.Fatal(err)
	}
	if r.PID == 0 || r.Addr == dashAddr || !strings.Contains(out.String(), dashAddr+" was taken") {
		t.Fatalf("started %+v:\n%s", r, out.String())
	}
	if log, _ := os.ReadFile(d.LogPath()); !strings.Contains(string(log), "can't serve on "+dashAddr) {
		t.Fatalf("dash.log doesn't say why:\n%s", log)
	}
}
