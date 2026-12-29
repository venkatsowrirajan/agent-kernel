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
// noreferrer in its rel, and a link inside it stays in the same tab. It
// returns how many links went off the dashboard.
func checkLinks(t *testing.T, where, page string) int {
	t.Helper()
	off := 0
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
			t.Errorf("%s: %s leaves the dashboard in the same tab", where, a)
		case !external && strings.Contains(a, "target="):
			t.Errorf("%s: %s stays on the dashboard but opens a new tab", where, a)
		}
		if external {
			off++
		}
	}
	return off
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
