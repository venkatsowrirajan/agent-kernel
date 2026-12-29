package main

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
	"github.com/venkatsowrirajan/agent-kernel/internal/testenv"
)

func TestDocCLI(t *testing.T) {
	home := t.TempDir()
	env := []string{"AK_HOME=" + home, "AK_TOKEN="}
	doc := filepath.Join(t.TempDir(), "ask.md")
	if err := os.WriteFile(doc, []byte("# Ask\n\n## Problem\n\nOne line.\n\n## Recommendation\n\nDo it.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := ak(t, env, "", append([]string{"doc"}, args...)...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("doc %v: code %d, want %q\n%s%s", args, code, want, out, stderr)
		}
	}
	run("usage: ak doc", "-h")
	run("no open docs", "list")
	run("registered doc 1 (ask.md, revision 1)", "add", "-file", doc, "-lane", "l1")
	run("1  ask.md  revision 1  open  "+doc, "list")
	run("hasn't sent answers yet", "show", "1")
	// show peeks: the answers stay unread, so the doc_answer item stays open.
	s, err := store.Open(supervisor.DBPath(home))
	if err != nil {
		t.Fatal(err)
	}
	d, err := store.GetDoc(s.DB, 1)
	if err == nil {
		err = store.AnswerDoc(s.DB, 1, store.DocAnswers{Sha: d.Sha256, Note: "yes"}, 100)
	}
	if err != nil {
		t.Fatal(err)
	}
	run(`Note: "yes"`, "show", "1")
	if d, err = store.GetDoc(s.DB, 1); err != nil || !d.Unread() {
		t.Fatalf("ak doc show marked the answers read: %+v, %v", d, err)
	}
	s.Close()
	run("closed doc 1", "close", "1")
	run("no open docs", "list")
	for _, args := range [][]string{{}, {"add"}, {"add", "-file", doc, "extra"}, {"list", "x"}, {"show"}, {"show", "x"},
		{"show", "-file", doc, "1"}, {"close", "99"}, {"bad"}} {
		if out, stderr, code := ak(t, env, "", append([]string{"doc"}, args...)...); code == 0 {
			t.Fatalf("accepted %v: %s%s", args, out, stderr)
		}
	}
	env = append(env, "AK_TOKEN=worker-token")
	if _, stderr, code := ak(t, env, "", "doc", "add", "-file", doc); code == 0 || !strings.Contains(stderr, "worker cannot") {
		t.Fatalf("worker registered a doc: %d %s", code, stderr)
	}
}

// A doc goes all the way round: ak doc add registers it, the user answers
// on a live ak dash's card, and after ak dash restarts the card still shows
// the picks and ak doc show reads them back by their full text.
func TestDocAnswerThroughDash(t *testing.T) {
	h := testenv.NewHome(t)
	t.Setenv("AK_HOME", h.Dir)
	h.CheckDB(t, supervisor.DBPath(home()))
	env := []string{"AK_HOME=" + h.Dir, "AK_TOKEN="}
	doc := filepath.Join(t.TempDir(), "loader.md")
	if err := os.WriteFile(doc, []byte("# Loader\n\n## Problem\n\nThe loader is slow.\n\n## Decisions\n\n"+
		"1. Which loader?\n   - Arrow [rec] it's columnar\n   - CSV\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, stderr, code := ak(t, env, "", "doc", "add", "-file", doc); code != 0 {
		t.Fatalf("ak doc add: %d %s%s", code, out, stderr)
	}

	base, c, secret, stop := startDash(t)
	page := waitPage(t, c, base, `data-doc="1" data-sha="`)
	sha := regexp.MustCompile(`data-doc="1" data-sha="(\w+)"`).FindStringSubmatch(page)
	form := url.Values{"doc": {"1"}, "sha": {sha[1]}, "pick.1": {"2"}, "note": {"CSV for now"}}
	req, _ := http.NewRequest("POST", base+"/docs/answer", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	req.Header.Set("X-Ak-Dash", secret)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /docs/answer: %d %s", resp.StatusCode, body)
	}
	stop()

	base, c, _, stop = startDash(t)
	defer stop()
	waitPage(t, c, base, `<input type="radio" name="pick.1" value="2" checked>`)
	out, stderr, code := ak(t, env, "", "doc", "show", "1")
	if code != 0 || !strings.Contains(out, `"CSV"`) || !strings.Contains(out, `"CSV for now"`) {
		t.Fatalf("ak doc show: %d\n%s%s", code, out, stderr)
	}
}

// startDash runs ak dash on AK_HOME, logs in and returns its address, a
// client holding the cookie, the action secret, and a stop that waits for
// it to end.
func startDash(t *testing.T) (base string, c *http.Client, secret string, stop func()) {
	t.Helper()
	var out syncBuf
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runDash(ctx, nil, nil, &out) }()
	stop = func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	login := regexp.MustCompile(`http://\S+/login\?t=\w+`)
	var u string
	for end := time.Now().Add(10 * time.Second); u == "" && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		u = login.FindString(out.String())
	}
	if u == "" {
		stop()
		t.Fatalf("ak dash printed no login URL:\n%s", out.String())
	}
	base = u[:strings.Index(u, "/login")]
	jar, _ := cookiejar.New(nil)
	c = &http.Client{Jar: jar, Timeout: 10 * time.Second}
	m := regexp.MustCompile(`data-secret="(\w+)"`).FindStringSubmatch(dashGet(t, c, u))
	if m == nil {
		stop()
		t.Fatal("the login page gave no action secret")
	}
	return base, c, m[1], stop
}

// waitPage is Decisions once it holds want: ak dash reads ak.db after it
// starts serving.
func waitPage(t *testing.T, c *http.Client, base, want string) string {
	t.Helper()
	page := ""
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if page = dashGet(t, c, base+"/"); strings.Contains(page, want) {
			return page
		}
	}
	t.Fatalf("Decisions never showed %s:\n%s", want, page)
	return ""
}

func dashGet(t *testing.T, c *http.Client, u string) string {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d %v", u, resp.StatusCode, err)
	}
	return string(b)
}
