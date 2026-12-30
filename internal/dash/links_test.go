package dash

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

var (
	anchor = regexp.MustCompile(`<a\s[^>]*>`)
	hrefOf = regexp.MustCompile(`\shref="([^"]*)"`)
	relOf  = regexp.MustCompile(`\srel="([^"]*)"`)
)

// checkLinks says what is wrong with the links in page: a link off the
// dashboard, such as a PR on GitHub, opens in a new tab with noopener and
// noreferrer in its rel, and a link inside it stays in the same tab. A
// decision doc's /docs/<id> page is the one dashboard link that may open a
// new tab, so the picks on its card survive reading it. It returns how many
// links went off the dashboard.
func checkLinks(t *testing.T, where, page string) int {
	t.Helper()
	bad, off := linkProblems(page)
	for _, b := range bad {
		t.Errorf("%s: %s", where, b)
	}
	return off
}

// linkProblems is checkLinks' rule: what is wrong with page's links, and how
// many went off the dashboard.
func linkProblems(page string) (bad []string, off int) {
	for _, a := range anchor.FindAllString(page, -1) {
		m := hrefOf.FindStringSubmatch(a)
		if m == nil {
			continue
		}
		external := strings.HasPrefix(m[1], "http://") || strings.HasPrefix(m[1], "https://")
		rel := ""
		if r := relOf.FindStringSubmatch(a); r != nil {
			rel = " " + r[1] + " "
		}
		newTab := strings.Contains(a, ` target="_blank"`) && strings.Contains(rel, " noopener ") && strings.Contains(rel, " noreferrer ")
		switch {
		case external && !newTab:
			bad = append(bad, a+" leaves the dashboard in the same tab")
		case !external && strings.HasPrefix(m[1], "/docs/") && strings.Contains(a, "target=") && !newTab:
			bad = append(bad, a+" opens a doc in a new tab without noopener noreferrer")
		case !external && !strings.HasPrefix(m[1], "/docs/") && strings.Contains(a, "target="):
			bad = append(bad, a+" stays on the dashboard but opens a new tab")
		}
		if external {
			off++
		}
	}
	return bad, off
}

// A doc link may open a new tab, and any other dashboard link still may not.
func TestLinkProblems(t *testing.T) {
	for _, tc := range []struct {
		a   string
		bad bool
	}{
		{`<a href="/docs/7" target="_blank" rel="noopener noreferrer">Open doc</a>`, false},
		{`<a href="/docs/7">Open doc</a>`, false},
		{`<a href="/docs/7" target="_blank">Open doc</a>`, true},
		{`<a href="/lanes" target="_blank" rel="noopener noreferrer">Lanes</a>`, true},
		{`<a href="/memory">Memory</a>`, false},
		{`<a href="https://github.com/o/r/pull/7">PR 7</a>`, true},
		{`<a href="https://github.com/o/r/pull/7" target="_blank" rel="noopener noreferrer">PR 7</a>`, false},
	} {
		if bad, _ := linkProblems(tc.a); (len(bad) > 0) != tc.bad {
			t.Errorf("%s: problems %q, want bad=%v", tc.a, bad, tc.bad)
		}
	}
}

// Every PR link on every tab opens in a new tab, and the tabs' own links
// don't.
func TestExternalLinksOpenNewTab(t *testing.T) {
	for _, tab := range pages {
		f := newFixture(t)
		f.demo()
		f.demoNotes()
		for _, m := range extra(tab.Page) {
			m(f)
		}
		r := newRig(t)
		r.leader.Store(true)
		r.srv.Poll()
		snap, err := Collect(context.Background(), f.reader(), now, stale)
		if err != nil {
			t.Fatal(err)
		}
		r.srv.live.snap = snap
		off := checkLinks(t, tab.Path, r.page(tab.Path))
		if (tab.Page == "decisions" || tab.Page == "lanes") && off == 0 {
			t.Errorf("%s: no PR link to check", tab.Path)
		}
	}
	// The brief "I'm back" shows links each item's PR.
	item := BackItem{Head: "Fix the upload test"}
	item.PRURL = "https://github.com/o/r/pull/7"
	page := render(t, "bitem", item)
	if checkLinks(t, "the brief", page) != 1 {
		t.Errorf("the brief's item has no PR link:\n%s", page)
	}
}
