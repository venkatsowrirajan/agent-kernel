package dash

import (
	"io/fs"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// contrastPairs is the Contrast table in docs/design/mocks/v2/README.md:
// each foreground token, the background it sits on, and the ratio it needs.
var contrastPairs = []struct {
	fg, bg string
	need   float64
}{
	{"ink", "bg", 4.5}, {"ink", "surface", 4.5}, {"ink", "hover", 4.5},
	{"muted", "bg", 4.5}, {"muted", "surface", 4.5}, {"muted", "hover", 4.5},
	{"accent", "surface", 4.5}, {"accent", "bg", 4.5},
	{"on-accent", "accent-fill", 4.5}, {"on-solid", "solid", 4.5},
	{"red-ink", "red-bg", 4.5}, {"red-ink", "surface", 4.5},
	{"amber-ink", "amber-bg", 4.5}, {"amber-ink", "surface", 4.5},
	{"blue-ink", "blue-bg", 4.5}, {"blue-ink", "surface", 4.5},
	{"teal-ink", "teal-bg", 4.5}, {"teal-ink", "surface", 4.5},
	{"purple-ink", "purple-bg", 4.5}, {"purple-ink", "surface", 4.5},
	{"green-ink", "green-bg", 4.5}, {"green-ink", "surface", 4.5},
	{"grey-ink", "grey-bg", 4.5}, {"grey-ink", "surface", 4.5},
	{"violet-ink", "violet-bg", 4.5}, {"violet-ink", "surface", 4.5},
	{"red-ink", "bg", 4.5}, {"amber-ink", "bg", 4.5},
	{"ink", "green-bg", 4.5}, {"accent", "amber-bg", 4.5},
	{"dot-live", "surface", 3}, {"dot-stale", "surface", 3},
	{"mark", "surface", 3}, {"mark", "bg", 3},
	{"accent-fill", "surface", 3},
}

// Every pair in the v2 README's Contrast table meets its ratio in both
// themes, read from the dash.css the binary serves.
func TestTokenContrast(t *testing.T) {
	b, err := fs.ReadFile(assets, "static/dash.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	light := tokens(t, css, ":root {")
	dark := tokens(t, css, "@media (prefers-color-scheme: dark) {\n  :root {")
	for name := range light {
		if _, ok := dark[name]; !ok {
			t.Errorf("--%s has no dark value", name)
		}
	}
	if len(contrastPairs) != 35 {
		t.Fatalf("%d pairs, but the README's table has 35", len(contrastPairs))
	}
	for theme, set := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range contrastPairs {
			fg, bg := set[p.fg], set[p.bg]
			if fg == "" || bg == "" {
				t.Errorf("%s: --%s or --%s isn't a colour token", theme, p.fg, p.bg)
				continue
			}
			if r := contrast(fg, bg); r < p.need {
				t.Errorf("%s: --%s %s on --%s %s is %.2f:1, needs %.1f:1", theme, p.fg, fg, p.bg, bg, r, p.need)
			}
		}
	}
	if r := contrast("#000000", "#ffffff"); math.Abs(r-21) > 0.01 {
		t.Fatalf("black on white reads %.2f:1", r)
	}
}

var hexToken = regexp.MustCompile(`--([a-z-]+):\s*(#[0-9a-f]{6})\b`)

// tokens returns the hex colour tokens in the block that opens at the
// first open in css.
func tokens(t *testing.T, css, open string) map[string]string {
	t.Helper()
	i := strings.Index(css, open)
	if i < 0 {
		t.Fatalf("dash.css has no %q", open)
	}
	block := css[i+len(open):]
	block = block[:strings.Index(block, "}")]
	out := map[string]string{}
	for _, m := range hexToken.FindAllStringSubmatch(block, -1) {
		out[m[1]] = m[2]
	}
	if len(out) < 20 {
		t.Fatalf("only %d colour tokens after %q", len(out), open)
	}
	return out
}

// contrast is WCAG 2's contrast ratio of two #rrggbb colours.
func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	return (math.Max(la, lb) + 0.05) / (math.Min(la, lb) + 0.05)
}

func luminance(hex string) float64 {
	var rgb [3]float64
	for i := range rgb {
		v, _ := strconv.ParseUint(hex[1+2*i:3+2*i], 16, 8)
		c := float64(v) / 255
		if c <= 0.04045 {
			c /= 12.92
		} else {
			c = math.Pow((c+0.055)/1.055, 2.4)
		}
		rgb[i] = c
	}
	return 0.2126*rgb[0] + 0.7152*rgb[1] + 0.0722*rgb[2]
}

// Every page is in v2, so dash.css holds no alias token for v1's names any
// more, and no stylesheet defines or reads one.
func TestNoAliasTokens(t *testing.T) {
	alias := regexp.MustCompile(`--(card|mute|ctl|md|quote|bad|unk)\b`)
	files, err := fs.Glob(assets, "static/*.css")
	if err != nil || len(files) < 5 {
		t.Fatalf("stylesheets %v, %v", files, err)
	}
	for _, f := range files {
		b, err := fs.ReadFile(assets, f)
		if err != nil {
			t.Fatal(err)
		}
		if got := alias.FindAllString(string(b), -1); len(got) > 0 {
			t.Errorf("%s names alias tokens %v", f, got)
		}
	}
}
