package memory

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSummary(t *testing.T) {
	long := strings.Repeat("word ", 40)
	for _, c := range []struct{ name, in, want string }{
		{"first sentence", "Use rg, not grep. Never search /.", "Use rg, not grep."},
		{"question and bang", "Is it done? Then merge!", "Is it done?"},
		{"no period", "use rg instead of grep", "use rg instead of grep"},
		{"newlines fold", "first line\nsecond line. Third.", "first line second line."},
		{"dot inside a word", "see internal/dash/act.go for it. More.", "see internal/dash/act.go for it."},
		{"abbreviation", "Pass a path (e.g. the main checkout) to -repo. Then more.",
			"Pass a path (e.g. the main checkout) to -repo."},
		{"long", long, strings.TrimSpace(strings.Repeat("word ", 19)) + " word…"},
		{"long sentence then more", strings.Repeat("abc ", 30) + "end. Next.", strings.TrimSpace(strings.Repeat("abc ", 25)) + "…"},
		{"one long word", strings.Repeat("x", 150), strings.Repeat("x", 100) + "…"},
		{"unicode", strings.Repeat("ünïcødé ", 20), strings.TrimSpace(strings.Repeat("ünïcødé ", 12)) + "…"},
		{"trailing comma dropped", strings.Repeat("a", 95) + ", bbbbbbbbbbbb", strings.Repeat("a", 95) + "…"},
		{"closing paren", "Done (see PR 1.) Then more.", "Done (see PR 1.)"},
		{"empty", "  ", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := Summary(c.in)
			if got != c.want {
				t.Errorf("Summary(%q)\n got %q\nwant %q", c.in, got, c.want)
			}
			if n := utf8.RuneCountInString(got); n > SummaryLen+1 {
				t.Errorf("Summary is %d runes, over %d", n, SummaryLen+1)
			}
		})
	}
}
