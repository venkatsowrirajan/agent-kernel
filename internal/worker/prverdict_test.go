package worker

import (
	"fmt"
	"strings"
	"testing"

	"github.com/venkatsowrirajan/agent-kernel/internal/skills/skillstest"
)

const (
	vHead = "0123456789abcdef0123456789abcdef01234567"
	vBase = "89abcdef0123456789abcdef0123456789abcdef"
)

func verdictBlock(body string) string {
	return "Findings in prose.\n\n```json review-verdict\n" + body + "\n```\n"
}

func goodVerdict(verdict, findings string) string {
	return `{"schema":1,"head_sha":"` + vHead + `","base_sha":"` + vBase + `","verdict":"` + verdict +
		`","intent":"stated","risk":{"level":"low","reason":"small"},"findings":` + findings + `,"coverage":{"reviewed":["a.go"],"unreviewed":[]}}`
}

var goodApprove = goodVerdict("approve", "[]")

// goodWheres are finding wheres ParsePRVerdict accepts. A finding with no
// line stays valid: the schema allows a bare path and "." for a missing
// test, a deleted line or a limitation. A range, a path with colons before
// a slash, a colon in a file name and padding around a line pass too,
// Unicode space included, as strings.TrimSpace trims it.
var goodWheres = []string{"a.go", ".", "a.go:3-9", "a.go:3-3", "dir/a.go:12", " a.go:12 ", "x:y/a.go", "dir/a:b.go", "a.go:x",
	"a.go:12\u00a0", "\u3000a.go:12", "a.go:999999999", "a.go:1-999999999", "a.go:\u00a0"}

// badVerdicts are reports ParsePRVerdict refuses, given head, with an error
// that holds want.
var badVerdicts = map[string]struct{ report, head, want string }{
	"wrong head":     {verdictBlock(goodApprove), vBase, "but the lane reviewed"},
	"six-digit head": {verdictBlock(strings.Replace(goodApprove, vHead, vHead[:6], 1)), vHead, "7 to 40 digits"},
	"padded wrong head": {verdictBlock(strings.Replace(goodApprove, vHead, vHead[:8]+strings.Repeat("0", 32), 1)), vBase,
		"but the lane reviewed"},
	"no kernel head":  {verdictBlock(goodApprove), "", "no recorded head"},
	"two blocks":      {verdictBlock(goodApprove) + verdictBlock(goodApprove), vHead, "2 verdict blocks; it must hold exactly one"},
	"malformed":       {verdictBlock(`{"schema":1,"head_sha":`), vHead, "malformed"},
	"unclosed fence":  {"```json review-verdict\n" + goodApprove, vHead, "never closes"},
	"four-tick close": {"```json review-verdict\n" + goodApprove + "\n````\n", vHead, "never closes"},
	"unknown schema":  {verdictBlock(strings.Replace(goodApprove, `"schema":1`, `"schema":2`, 1)), vHead, "unknown verdict schema 2"},
	"schema string":   {verdictBlock(strings.Replace(goodApprove, `"schema":1`, `"schema":"1"`, 1)), vHead, "unknown verdict schema"},
	"extra field":     {verdictBlock(strings.Replace(goodApprove, `"risk":`, `"extra":true,"risk":`, 1)), vHead, "unknown key"},
	"extra in finding": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go","text":"x","confidence":90,"fix":"y"}]`)), vHead, "unknown key"},
	"duplicate key":      {verdictBlock(strings.Replace(goodApprove, `"level":"low"`, `"level":"low","level":"high"`, 1)), vHead, "duplicate"},
	"bad verdict":        {verdictBlock(goodVerdict("lgtm", "[]")), vHead, "isn't approve or request_changes"},
	"bad risk":           {verdictBlock(strings.Replace(goodApprove, `"level":"low"`, `"level":"none"`, 1)), vHead, "risk needs a level"},
	"risk string":        {verdictBlock(strings.Replace(goodApprove, `{"level":"low","reason":"small"}`, `"low"`, 1)), vHead, "malformed"},
	"no reason":          {verdictBlock(strings.Replace(goodApprove, `"reason":"small"`, `"reason":""`, 1)), vHead, "risk needs a reason"},
	"unreviewed approve": {verdictBlock(strings.Replace(goodApprove, `"unreviewed":[]`, `"unreviewed":["b.go"]`, 1)), vHead, "unreviewed"},
	"sha256 head":        {verdictBlock(strings.Replace(goodApprove, vHead, vHead+vHead[:24], 1)), vHead + vHead[:24], "head_sha"},
	"case variant":       {verdictBlock(strings.Replace(goodApprove, `"verdict":"approve"`, `"verdict":"request_changes","Verdict":"approve"`, 1)), vHead, `unknown key "Verdict"`},
	"upper head key":     {verdictBlock(strings.Replace(goodApprove, `"head_sha"`, `"HEAD_SHA"`, 1)), vHead, `unknown key "HEAD_SHA"`},
	"case in risk":       {verdictBlock(strings.Replace(goodApprove, `"level"`, `"Level"`, 1)), vHead, `risk has unknown key "Level"`},
	"case in coverage":   {verdictBlock(strings.Replace(goodApprove, `"unreviewed"`, `"Unreviewed"`, 1)), vHead, `coverage has unknown key`},
	"case in finding": {verdictBlock(goodVerdict("request_changes",
		`[{"Severity":"nit","where":"a.go","text":"x","confidence":90}]`)), vHead, `finding 1 has unknown key "Severity"`},
	"empty where": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":" ","text":"x","confidence":90}]`)), vHead, "no where"},
	"null where": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":null,"text":"x","confidence":90}]`)), vHead, "no where"},
	"missing where": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","text":"x","confidence":90}]`)), vHead, "no where"},
	"junk after a line": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:12x","text":"x","confidence":90}]`)), vHead, `finding 1: where "a.go:12x" names a line`},
	"ten-digit line": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:1234567890","text":"x","confidence":90}]`)), vHead, "names a line"},
	"overflowing line": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:99999999999999999999","text":"x","confidence":90}]`)), vHead, "names a line"},
	"space for a path": {verdictBlock(goodVerdict("request_changes",
		"[{\"severity\":\"nit\",\"where\":\"\u00a0:12\",\"text\":\"x\",\"confidence\":90}]")), vHead, "names a line"},
	"negative line": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:-3","text":"x","confidence":90}]`)), vHead, "names a line"},
	"line zero": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:0","text":"x","confidence":90}]`)), vHead, "names a line"},
	"backward range": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go:9-3","text":"x","confidence":90}]`)), vHead, "ends before it starts"},
	"space before close": {"```json review-verdict\n" + goodApprove + "\n``` \n", vHead, "never closes"},
	"bad intent":         {verdictBlock(strings.Replace(goodApprove, `"intent":"stated"`, `"intent":"yes"`, 1)), vHead, "intent"},
	"no intent":          {verdictBlock(strings.Replace(goodApprove, `"intent":"stated",`, ``, 1)), vHead, "intent"},
	"short base":         {verdictBlock(strings.Replace(goodApprove, vBase, vBase[:12], 1)), vHead, "base_sha"},
	"labelled not json":  {"```json review-verdict\nverdict: approve\n```", vHead, "malformed"},
	"bad severity": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"critical","where":"a.go","text":"x","confidence":90}]`)), vHead, "severity"},
	"bad confidence": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go","text":"x","confidence":101}]`)), vHead, "confidence"},
	"no findings":        {verdictBlock(strings.Replace(goodApprove, `"findings":[],`, ``, 1)), vHead, "findings is missing"},
	"blank reviewed":     {verdictBlock(strings.Replace(goodApprove, `"reviewed":["a.go"]`, `"reviewed":["a.go"," "]`, 1)), vHead, "coverage reviewed entry 2 is blank"},
	"null unreviewed":    {verdictBlock(strings.Replace(goodVerdict("request_changes", "[]"), `"unreviewed":[]`, `"unreviewed":[null]`, 1)), vHead, "coverage unreviewed entry 1 is blank"},
	"approve unreviewed": {verdictBlock(strings.Replace(goodApprove, `"reviewed":["a.go"]`, `"reviewed":[]`, 1)), vHead, "approve needs at least one reviewed path"},
	"no coverage":        {verdictBlock(strings.Replace(goodApprove, `,"coverage":{"reviewed":["a.go"],"unreviewed":[]}`, ``, 1)), vHead, "coverage"},
	"null coverage":      {verdictBlock(strings.Replace(goodApprove, `{"reviewed":["a.go"],"unreviewed":[]}`, `null`, 1)), vHead, "coverage"},
	"string unreviewed":  {verdictBlock(strings.Replace(goodApprove, `"unreviewed":[]`, `"unreviewed":"b.go"`, 1)), vHead, "malformed"},
	"null unreviewed list": {verdictBlock(strings.Replace(goodApprove, `"unreviewed":[]`, `"unreviewed":null`, 1)), vHead,
		"coverage unreviewed is null"},
	"object reviewed": {verdictBlock(strings.Replace(goodApprove, `"reviewed":["a.go"]`, `"reviewed":{"a.go":1}`, 1)), vHead, "malformed"},
	"no head":         {verdictBlock(strings.Replace(goodApprove, `"head_sha":"`+vHead+`",`, ``, 1)), vHead, "head_sha"},
	"approve should_fix": {verdictBlock(goodVerdict("approve",
		`[{"severity":"should_fix","where":"a.go","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
	"approve ask_user": {verdictBlock(goodVerdict("approve",
		`[{"severity":"ask_user","where":"a.go","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
	"low confidence": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go","text":"x","confidence":79}]`)), vHead, "confidence"},
	"decimal confidence": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go","text":"x","confidence":90.0}]`)), vHead, "malformed"},
	"approve blocks": {verdictBlock(goodVerdict("approve",
		`[{"severity":"blocking","where":"a.go","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
	"two objects": {verdictBlock(goodApprove + goodApprove), vHead, "malformed"},
	// strings.TrimSpace trims Unicode spaces too, so these are blank.
	"no-break space text": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"a.go","text":"\u00a0","confidence":90}]`)), vHead, "no text"},
	"next line where": {verdictBlock(goodVerdict("request_changes",
		`[{"severity":"nit","where":"\u0085","text":"x","confidence":90}]`)), vHead, "no where"},
	"em space reason":       {verdictBlock(strings.Replace(goodApprove, `"reason":"small"`, `"reason":"\u2003\u3000"`, 1)), vHead, "risk needs a reason"},
	"vertical tab reviewed": {verdictBlock(strings.Replace(goodApprove, `"reviewed":["a.go"]`, `"reviewed":["\u000b"]`, 1)), vHead, "coverage reviewed entry 1 is blank"},
}

// askFindings are an ask_user finding and a nit.
const askFindings = `[{"severity":"ask_user","where":"a.go:3","text":"is this on purpose?","confidence":85},` +
	`{"severity":"nit","where":"a.go:9","text":"name","confidence":90}]`

func TestParsePRVerdict(t *testing.T) {
	v, err := ParsePRVerdict(verdictBlock(goodVerdict("request_changes", askFindings)), strings.ToUpper(vHead))
	if err != nil || v == nil {
		t.Fatalf("good block: %v %v", v, err)
	}
	if v.HeadSHA != vHead || v.Count(SevAskUser) != 1 || v.Count(SevNit) != 1 || v.Clean() {
		t.Fatalf("parsed %+v", v)
	}
	if got := v.Summary(); got != "request_changes at 0123456, risk low: 0 blocking, 0 should_fix, 1 ask_user, 1 nit" {
		t.Fatalf("summary %q", got)
	}
	clean, err := ParsePRVerdict(verdictBlock(goodVerdict("approve", "[]")), vHead)
	if err != nil || !clean.Clean() || !strings.HasPrefix(clean.Summary(), "approve (clean)") {
		t.Fatalf("clean approve: %+v %v", clean, err)
	}
	// Only the labelled fence holds a verdict: quoted JSON with a schema key,
	// such as registry.json or a JSON Schema, is left alone.
	quoted := "```json\n" + goodVerdict("approve", "[]") + "\n```\n```\n{\"schema\": \"x\"}\n```\n"
	if v, err := ParsePRVerdict(quoted+verdictBlock(goodVerdict("approve", "[]")), vHead); v == nil || err != nil {
		t.Fatalf("quoted JSON next to the block: %v %v", v, err)
	}
	if v, err := ParsePRVerdict(quoted, vHead); v != nil || err != nil {
		t.Fatalf("quoted JSON alone: %v %v", v, err)
	}
	// Only CR is trimmed from a fence line, so an opener with a trailing space
	// isn't one, and a CRLF report still parses.
	if v, err := ParsePRVerdict("```json review-verdict \n"+goodVerdict("approve", "[]")+"\n```\n", vHead); v != nil || err != nil {
		t.Fatalf("opener with a trailing space: %v %v", v, err)
	}
	crlf := strings.ReplaceAll(verdictBlock(goodVerdict("approve", "[]")), "\n", "\r\n")
	if v, err := ParsePRVerdict(crlf, vHead); v == nil || err != nil {
		t.Fatalf("CRLF report: %v %v", v, err)
	}
	for _, where := range goodWheres {
		f := `[{"severity":"nit","where":"` + where + `","text":"x","confidence":90}]`
		if v, err := ParsePRVerdict(verdictBlock(goodVerdict("request_changes", f)), vHead); v == nil || err != nil {
			t.Errorf("where %q: %v %v", where, v, err)
		}
	}
	// The block can sit anywhere in the report, not only at its end.
	if v, err := ParsePRVerdict(verdictBlock(goodVerdict("approve", "[]"))+"\nReview log follows.\n", vHead); v == nil || err != nil {
		t.Fatalf("block before more prose: %v %v", v, err)
	}
	// Prose and other fenced blocks, such as quoted code, aren't verdicts.
	none, err := ParsePRVerdict("No block.\n\n```go\nfunc f() {}\n```\n", vHead)
	if none != nil || err != nil {
		t.Fatalf("no block: %v %v", none, err)
	}

	for name, c := range badVerdicts {
		v, err := ParsePRVerdict(c.report, c.head)
		if v != nil || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v %v, want an error with %q", name, v, err, c.want)
		}
	}
}

// A request_changes verdict with no findings is accepted, not rejected: it is
// a review that couldn't finish clean, and it never reads as clean.
func TestPRVerdictRequestChangesNoFindings(t *testing.T) {
	v, err := ParsePRVerdict(verdictBlock(goodVerdict("request_changes", "[]")), vHead)
	if err != nil || v == nil {
		t.Fatalf("request_changes with no findings rejected: %v", err)
	}
	if v.Verdict != "request_changes" || len(v.Findings) != 0 || v.Clean() {
		t.Fatalf("request_changes with no findings: %+v, clean %v", v, v.Clean())
	}
}

// A reviewer that leaves an empty coverage list out still gets its verdict
// stored, with that list empty. The published schema asks for both lists, so
// this is the parser being lenient, not the contract changing.
func TestPRVerdictOmittedCoverageList(t *testing.T) {
	for name, c := range map[string]struct{ body, list string }{
		"no unreviewed": {strings.Replace(goodApprove, `,"unreviewed":[]`, ``, 1), "unreviewed"},
		"no reviewed": {strings.Replace(goodVerdict("request_changes", "[]"), `"reviewed":["a.go"],`, ``, 1),
			"reviewed"},
		"neither": {strings.Replace(goodVerdict("request_changes", "[]"), `"reviewed":["a.go"],"unreviewed":[]`, ``, 1),
			"reviewed"},
	} {
		v, err := ParsePRVerdict(verdictBlock(c.body), vHead)
		if err != nil || v == nil {
			t.Fatalf("%s: %v %v", name, v, err)
		}
		if v.Coverage.Reviewed == nil || v.Coverage.Unreviewed == nil {
			t.Fatalf("%s: coverage %+v, want both lists set", name, v.Coverage)
		}
		if got := map[string][]string{"reviewed": v.Coverage.Reviewed, "unreviewed": v.Coverage.Unreviewed}[c.list]; len(got) != 0 {
			t.Errorf("%s: %s = %q, want empty", name, c.list, got)
		}
		if err := skillstest.ValidateJSON(PRVerdictJSONSchema, []byte(c.body)); err == nil {
			t.Errorf("%s: the schema accepted a block with a coverage list left out", name)
		}
	}
	// An approve still needs a reviewed path, so leaving reviewed out of one
	// is refused.
	approve := strings.Replace(goodApprove, `"reviewed":["a.go"],`, ``, 1)
	if v, err := ParsePRVerdict(verdictBlock(approve), vHead); v != nil || err == nil ||
		!strings.Contains(err.Error(), "approve needs at least one reviewed path") {
		t.Fatalf("approve with no reviewed list: %v %v", v, err)
	}
}

// The kernel knows the reviewed head, and git knows the base, so a reviewer
// that writes either as a prefix, or pads a prefix with zeros, still gets
// its verdict stored, on the full SHAs. A SHA that names another commit, or
// no single one, is still refused.
func TestPRVerdictSHAs(t *testing.T) {
	other := "89abcdef00000000000000000000000000000001" // shares vBase's first 8 digits
	// zeroBase's prefix ends in zeros of its own, so padding it hides where
	// the prefix stops.
	zeroBase := "cf1e980012345678901234567890123456789012"
	repo := []string{vHead, vBase, other, zeroBase}
	commits := func(sha string) (string, error) {
		var found []string
		for _, c := range repo {
			if strings.HasPrefix(c, sha) {
				found = append(found, c)
			}
		}
		if len(found) != 1 {
			return "", fmt.Errorf("%d commits", len(found))
		}
		return found[0], nil
	}
	padded := func(sha string, n int) string { return sha[:n] + strings.Repeat("0", 40-n) }
	for name, c := range map[string]struct{ head, base string }{
		"full":                               {vHead, vBase},
		"short head":                         {vHead[:7], vBase},
		"padded head":                        {padded(vHead, 8), vBase},
		"short base":                         {vHead, vBase[:10]},
		"padded base":                        {vHead, padded(vBase, 10)},
		"padded both":                        {padded(vHead, 12), padded(vBase, 12)},
		"padded base whose prefix ends in 0": {vHead, padded(zeroBase, 8)},
	} {
		body := strings.Replace(strings.Replace(goodApprove, vHead, c.head, 1), vBase, c.base, 1)
		v, err := ParsePRVerdictWith(verdictBlock(body), vHead, commits)
		want := vBase
		if strings.HasPrefix(c.base, zeroBase[:6]) {
			want = zeroBase
		}
		if err != nil || v == nil || v.HeadSHA != vHead || v.BaseSHA != want {
			t.Errorf("%s: %+v %v, want head %s and base %s", name, v, err, vHead, want)
		}
	}
	for name, c := range map[string]struct{ head, base, want string }{
		"ambiguous base":  {vHead, vBase[:8], `base_sha "89abcdef" names no single commit`},
		"unknown base":    {vHead, "fedcba9", `base_sha "fedcba9" names no single commit`},
		"wrong full base": {vHead, strings.Repeat("f", 40), "names no single commit"},
		// Padding past an ambiguous prefix can't pick one commit.
		"padded ambiguous base": {vHead, padded(vBase, 8), "names no single commit"},
		"wrong head":            {vBase, vBase, "but the lane reviewed " + vHead},
		"wrong short head":      {vBase[:7], vBase, "but the lane reviewed"},
		"short base, no git":    {vHead, vBase[:10], "isn't a full lowercase hex commit"},
	} {
		var cs Commits = commits
		if strings.HasSuffix(name, "no git") {
			cs = nil
		}
		body := strings.Replace(strings.Replace(goodApprove, vHead, c.head, 1), vBase, c.base, 1)
		if v, err := ParsePRVerdictWith(verdictBlock(body), vHead, cs); v != nil || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v %v, want an error with %q", name, v, err, c.want)
		}
	}
}
