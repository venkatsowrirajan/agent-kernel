package worker

import (
	"strings"
	"testing"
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
		`","risk":{"level":"low","reason":"small"},"findings":` + findings + `,"coverage":{"reviewed":["a.go"],"unreviewed":[]}}`
}

func TestParsePRVerdict(t *testing.T) {
	ask := `[{"severity":"ask_user","where":"a.go:3","text":"is this on purpose?","confidence":85},` +
		`{"severity":"nit","where":"a.go:9","text":"name","confidence":90}]`
	v, err := ParsePRVerdict(verdictBlock(goodVerdict("request_changes", ask)), strings.ToUpper(vHead))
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
	// request_changes with no finding is a review that couldn't finish clean.
	if v, err := ParsePRVerdict(verdictBlock(goodVerdict("request_changes", "[]")), vHead); v == nil || err != nil || v.Clean() {
		t.Fatalf("request_changes with no findings: %v %v", v, err)
	}
	// Prose and other fenced blocks, such as quoted code, aren't verdicts.
	none, err := ParsePRVerdict("No block.\n\n```go\nfunc f() {}\n```\n", vHead)
	if none != nil || err != nil {
		t.Fatalf("no block: %v %v", none, err)
	}

	good := goodVerdict("approve", "[]")
	for name, c := range map[string]struct{ report, head, want string }{
		"wrong head":      {verdictBlock(good), vBase, "but the lane reviewed"},
		"short head":      {verdictBlock(strings.Replace(good, vHead, vHead[:12], 1)), vHead, "full lowercase hex"},
		"no kernel head":  {verdictBlock(good), "", "no recorded head"},
		"two blocks":      {verdictBlock(good) + verdictBlock(good), vHead, "2 verdict blocks"},
		"malformed":       {verdictBlock(`{"schema":1,"head_sha":`), vHead, "malformed"},
		"unclosed fence":  {"```json review-verdict\n" + good, vHead, "never closes"},
		"four-tick close": {"```json review-verdict\n" + good + "\n````\n", vHead, "never closes"},
		"unknown schema":  {verdictBlock(strings.Replace(good, `"schema":1`, `"schema":2`, 1)), vHead, "unknown verdict schema 2"},
		"schema string":   {verdictBlock(strings.Replace(good, `"schema":1`, `"schema":"1"`, 1)), vHead, "unknown verdict schema"},
		"extra field":     {verdictBlock(strings.Replace(good, `"risk":`, `"extra":true,"risk":`, 1)), vHead, "unknown field"},
		"extra in finding": {verdictBlock(goodVerdict("request_changes",
			`[{"severity":"nit","where":"","text":"x","confidence":90,"fix":"y"}]`)), vHead, "unknown field"},
		"duplicate key":      {verdictBlock(strings.Replace(good, `"level":"low"`, `"level":"low","level":"high"`, 1)), vHead, "duplicate"},
		"bad verdict":        {verdictBlock(goodVerdict("lgtm", "[]")), vHead, "isn't approve or request_changes"},
		"bad risk":           {verdictBlock(strings.Replace(good, `"level":"low"`, `"level":"none"`, 1)), vHead, "risk needs a level"},
		"risk string":        {verdictBlock(strings.Replace(good, `{"level":"low","reason":"small"}`, `"low"`, 1)), vHead, "malformed"},
		"no reason":          {verdictBlock(strings.Replace(good, `"reason":"small"`, `"reason":""`, 1)), vHead, "risk needs a reason"},
		"unreviewed approve": {verdictBlock(strings.Replace(good, `"unreviewed":[]`, `"unreviewed":["b.go"]`, 1)), vHead, "unreviewed"},
		"short base":         {verdictBlock(strings.Replace(good, vBase, vBase[:12], 1)), vHead, "base_sha"},
		"labelled not json":  {"```json review-verdict\nverdict: approve\n```", vHead, "malformed"},
		"bad severity": {verdictBlock(goodVerdict("request_changes",
			`[{"severity":"critical","where":"","text":"x","confidence":90}]`)), vHead, "severity"},
		"bad confidence": {verdictBlock(goodVerdict("request_changes",
			`[{"severity":"nit","where":"","text":"x","confidence":101}]`)), vHead, "confidence"},
		"no findings": {verdictBlock(strings.Replace(good, `"findings":[],`, ``, 1)), vHead, "findings is missing"},
		"no coverage": {verdictBlock(strings.Replace(good, `,"coverage":{"reviewed":["a.go"],"unreviewed":[]}`, ``, 1)), vHead, "coverage"},
		"approve should_fix": {verdictBlock(goodVerdict("approve",
			`[{"severity":"should_fix","where":"a.go","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
		"approve ask_user": {verdictBlock(goodVerdict("approve",
			`[{"severity":"ask_user","where":"a.go","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
		"low confidence": {verdictBlock(goodVerdict("request_changes",
			`[{"severity":"nit","where":"","text":"x","confidence":79}]`)), vHead, "confidence"},
		"decimal confidence": {verdictBlock(goodVerdict("request_changes",
			`[{"severity":"nit","where":"","text":"x","confidence":90.0}]`)), vHead, "malformed"},
		"approve blocks": {verdictBlock(goodVerdict("approve",
			`[{"severity":"blocking","where":"","text":"x","confidence":90}]`)), vHead, "approve can't carry"},
		"two objects": {verdictBlock(good + good), vHead, "malformed"},
	} {
		v, err := ParsePRVerdict(c.report, c.head)
		if v != nil || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v %v, want an error with %q", name, v, err, c.want)
		}
	}
}
