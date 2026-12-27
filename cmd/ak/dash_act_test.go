package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/dash"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// The page answers a worker's question through ak dash: the lane requeues,
// its worker runs on the answer and delivers it. Sending the same answer
// again, for the question that's gone, comes back refused on the event's
// status, as SendDash's guard words it.
func TestDashAnswerRunsLaneTmux(t *testing.T) {
	needTmux(t)
	d := newDemo(t)
	d.supervise(t)
	id := strings.Fields(d.run(d.bin, "submit", "-repo", d.repo, "ASK FIRST: add a greeting file"))[0]
	state := func() supervisor.LaneView {
		t.Helper()
		var vs []supervisor.LaneView
		if err := json.Unmarshal([]byte(d.run(d.bin, "status", "-json")), &vs); err != nil || len(vs) != 1 {
			t.Fatalf("status: %v %+v", err, vs)
		}
		return vs[0]
	}
	waitState := func(want string) supervisor.LaneView {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			v := state()
			got := v.State
			if v.ParkedReason != "" {
				got += "/" + v.ParkedReason
			}
			if got == want {
				return v
			}
			if time.Now().After(deadline) {
				t.Fatalf("lane is %s, want %s\n%s", got, want, d.run(d.bin, "show", id))
			}
		}
	}
	waitState("parked/decision")

	// ak dash refuses to run in a worker's environment.
	var env []string
	for _, kv := range d.env {
		if !strings.HasPrefix(kv, "AK_TOKEN=") {
			env = append(env, kv)
		}
	}
	srv := exec.Command(d.bin, "dash", "-foreground")
	srv.Env = env
	out, err := srv.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Process.Signal(os.Interrupt); srv.Wait() })
	lines := bufio.NewScanner(out)
	if !lines.Scan() {
		t.Fatalf("ak dash printed nothing: %v", lines.Err())
	}
	login := regexp.MustCompile(`http://\S+/login\?t=\w+`).FindString(lines.Text())
	if login == "" {
		t.Fatalf("no login URL in %q", lines.Text())
	}
	go io.Copy(io.Discard, out)
	base := login[:strings.Index(login, "/login")]
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 10 * time.Second}
	get := func(path string) string {
		t.Helper()
		resp, err := c.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	secret := regexp.MustCompile(`data-secret="(\w+)"`).FindStringSubmatch(get(login[len(base):]))
	if secret == nil {
		t.Fatal("the login page carries no action secret")
	}

	// The card's form, once ak dash has read the question and the guards.
	formRE := regexp.MustCompile(`<form class="acts" data-key="[^"]*" data-lane="` + id +
		`" data-at-move="(\d+)" data-decision="(\d+)" hidden>`)
	var guards []string
	for end := time.Now().Add(10 * time.Second); guards == nil; time.Sleep(100 * time.Millisecond) {
		page := get("/")
		if strings.Contains(page, `data-act="on"`) {
			guards = formRE.FindStringSubmatch(page)
		}
		if guards == nil && time.Now().After(end) {
			t.Fatalf("no live answer form for %s:\n%s", id, page)
		}
	}
	act := func(nonce string) string {
		t.Helper()
		form := url.Values{"kind": {"answer"}, "lane": {id}, "at_move": {guards[1]}, "decision": {guards[2]},
			"pick": {"2"}, "nonce": {nonce}}
		req, _ := http.NewRequest("POST", base+"/lanes/act", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", base)
		req.Header.Set(dash.ActionHeader, secret[1])
		resp, err := c.Do(req) // follows the 303 to the event's status
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Request.URL.Path, "/events/") {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST: %d at %s: %s", resp.StatusCode, resp.Request.URL, b)
		}
		return resp.Request.URL.Path
	}
	final := func(path string) string {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if ev := get(path); strings.Contains(ev, "data-final") {
				return ev
			}
			if time.Now().After(end) {
				t.Fatalf("event %s never settled: %s", path, get(path))
			}
		}
	}
	if ev := final(act("page-answer-0000000001")); !strings.Contains(ev, `data-state="applied"`) {
		t.Fatalf("the answer: %s", ev)
	}
	if v := waitState("following"); v.PRURL == "" {
		t.Fatalf("no PR: %+v", v)
	}
	if got := d.run("git", "-C", d.origin, "show", "ak/"+id+":GREETING.txt"); got != "hi from lane "+id+"\n" {
		t.Fatalf("pushed GREETING.txt is %q", got)
	}
	ev := final(act("page-answer-0000000002"))
	if !strings.Contains(ev, `data-state="refused"`) || !strings.Contains(ev, "question "+guards[2]+" is no longer open") {
		t.Fatalf("the stale answer: %s", ev)
	}
}
