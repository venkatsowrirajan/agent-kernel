package worker

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// PRVerdictSchema is the verdict block schema the kernel reads.
const PRVerdictSchema = 1

// PRVerdictFence is the info string of the verdict block's opening fence.
const PRVerdictFence = "json review-verdict"

// SevAskUser marks a finding that challenges what looks like deliberate
// intent: the user decides it, not the author.
const SevAskUser = "ask_user"

var (
	prSeverities = []string{SevBlocking, SevShouldFix, SevNit, SevAskUser}
	prVerdicts   = []string{"approve", "request_changes"}
	prRisks      = []string{"low", "medium", "high"}
	prIntents    = []string{"stated", "missing"}
	shaRE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// A reviewer may write a commit as a prefix of at least 7 hex digits,
	// or pad one with zeros to 40.
	shaPrefixRE = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
)

// minPrefix is the fewest hex digits a reviewer's SHA needs to name a commit.
const minPrefix = 7

// Commits resolves a commit SHA or a prefix of one to the full SHA of the
// one commit it names, and errs when it names none or several.
type Commits func(prefix string) (string, error)

// ParsePRVerdict finds the typed verdict block a PR review's report holds
// and parses it strictly. The report holds exactly one block, anywhere. head is the PR head the kernel fetched for the
// review: the report is the worker's text and untrusted, so the block's
// head_sha only has to agree with it. It returns nil and no error when the
// report has no block. A block opens with a line of exactly
// "```json review-verdict" and closes with a line of exactly "```". Other
// fenced blocks, such as quoted JSON with a schema key, are never verdicts.
func ParsePRVerdict(report, head string) (*store.PRVerdict, error) {
	return ParsePRVerdictWith(report, head, nil)
}

// ParsePRVerdictWith is ParsePRVerdict that also reads the block's SHAs
// loosely, as the kernel knows the commits they mean. A head_sha that is a
// prefix of head, or such a prefix padded with zeros to 40 digits, is
// stored as head. A base_sha is resolved by commits: a full SHA must name a
// commit, a prefix must name exactly one, and a padded one is read as the
// prefix before its zeros. With commits nil, base_sha must be a full SHA,
// which is then taken as written.
func ParsePRVerdictWith(report, head string, commits Commits) (*store.PRVerdict, error) {
	blocks, err := verdictBlocks(report)
	if err != nil {
		return nil, err
	}
	switch len(blocks) {
	case 0:
		return nil, nil
	case 1:
	default:
		return nil, fmt.Errorf("the report has %d verdict blocks; it must hold exactly one", len(blocks))
	}
	raw := []byte(blocks[0])
	// json.Unmarshal refuses trailing text, so this also holds the block to
	// one object.
	var probe struct {
		Schema json.RawMessage `json:"schema"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	if s := string(probe.Schema); s != fmt.Sprint(PRVerdictSchema) {
		return nil, fmt.Errorf("unknown verdict schema %s; the kernel reads schema %d", s, PRVerdictSchema)
	}
	if err := uniqueReviewKeys(json.NewDecoder(bytes.NewReader(raw))); err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	// encoding/json matches keys case-insensitively even with
	// DisallowUnknownFields, so "Verdict" would fill verdict. Check every key
	// exactly first.
	if err := exactKeys(raw); err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var v store.PRVerdict
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	if err := checkPRVerdict(&v); err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	if head == "" {
		return nil, errors.New("the kernel has no recorded head for this review")
	}
	head = strings.ToLower(head)
	if !sameCommit(v.HeadSHA, head) {
		return nil, fmt.Errorf("the verdict is for head %s, but the lane reviewed %s", v.HeadSHA, head)
	}
	v.HeadSHA = head
	base, err := resolveBase(v.BaseSHA, commits)
	if err != nil {
		return nil, fmt.Errorf("malformed verdict block: %v", err)
	}
	v.BaseSHA = base
	return &v, nil
}

// sameCommit reports whether sha, as a reviewer wrote it, names full: it is
// full, a prefix of it, or a prefix of it padded with zeros to 40 digits.
// The shared prefix must be minPrefix digits or more.
func sameCommit(sha, full string) bool {
	if sha == full {
		return true
	}
	n := 0
	for n < len(sha) && n < len(full) && sha[n] == full[n] {
		n++
	}
	if n < minPrefix {
		return false
	}
	return n == len(sha) || len(sha) == 40 && strings.Trim(sha[n:], "0") == ""
}

// resolveBase is the full SHA of the commit base_sha names. See
// ParsePRVerdictWith.
func resolveBase(sha string, commits Commits) (string, error) {
	if commits == nil {
		if !shaRE.MatchString(sha) {
			return "", fmt.Errorf("base_sha %q isn't a full lowercase hex commit", sha)
		}
		return sha, nil
	}
	full, err := commits(sha)
	if err == nil {
		return full, nil
	}
	// A padded prefix names no commit in full, so try the digits before the
	// zeros. The real prefix can end in zeros too, so keep at least
	// minPrefix digits. They must still name exactly one commit.
	if p := strings.TrimRight(sha, "0"); len(sha) == 40 && p != sha {
		if full, perr := commits(sha[:max(len(p), minPrefix)]); perr == nil {
			return full, nil
		}
	}
	return "", fmt.Errorf("base_sha %q names no single commit in the repo (%v)", sha, err)
}

func checkPRVerdict(v *store.PRVerdict) error {
	switch {
	case !shaPrefixRE.MatchString(v.HeadSHA):
		return fmt.Errorf("head_sha %q isn't a lowercase hex commit of 7 to 40 digits", v.HeadSHA)
	case !shaPrefixRE.MatchString(v.BaseSHA):
		return fmt.Errorf("base_sha %q isn't a lowercase hex commit of 7 to 40 digits", v.BaseSHA)
	case !slices.Contains(prVerdicts, v.Verdict):
		return fmt.Errorf("verdict %q isn't approve or request_changes", v.Verdict)
	case !slices.Contains(prIntents, v.Intent):
		return fmt.Errorf("intent %q isn't stated or missing", v.Intent)
	case v.Risk == nil || !slices.Contains(prRisks, v.Risk.Level):
		return errors.New("risk needs a level of low, medium or high")
	case strings.TrimSpace(v.Risk.Reason) == "":
		return errors.New("risk needs a reason")
	case v.Findings == nil:
		return errors.New("findings is missing; pass [] for none")
	case v.Coverage == nil:
		return errors.New("coverage is missing; it needs reviewed and unreviewed lists")
	}
	// The contract asks for both lists even when empty, but a reviewer that
	// leaves an empty one out still meant it empty. exactKeys refuses an
	// explicit null.
	if v.Coverage.Reviewed == nil {
		v.Coverage.Reviewed = []string{}
	}
	if v.Coverage.Unreviewed == nil {
		v.Coverage.Unreviewed = []string{}
	}
	for name, paths := range map[string][]string{"reviewed": v.Coverage.Reviewed, "unreviewed": v.Coverage.Unreviewed} {
		for i, p := range paths {
			// A null entry decodes as "".
			if strings.TrimSpace(p) == "" {
				return fmt.Errorf("coverage %s entry %d is blank", name, i+1)
			}
		}
	}
	for i, f := range v.Findings {
		switch {
		case !slices.Contains(prSeverities, f.Severity):
			return fmt.Errorf("finding %d: severity %q isn't blocking, should_fix, nit or ask_user", i+1, f.Severity)
		case strings.TrimSpace(f.Where) == "":
			return fmt.Errorf("finding %d has no where", i+1)
		case devlane.BadAnchor(f.Where) != "":
			return fmt.Errorf("finding %d: %s", i+1, devlane.BadAnchor(f.Where))
		case strings.TrimSpace(f.Text) == "":
			return fmt.Errorf("finding %d has no text", i+1)
		case f.Confidence == nil || *f.Confidence < 80 || *f.Confidence > 100:
			return fmt.Errorf("finding %d: confidence must be 80 to 100", i+1)
		}
	}
	if v.Verdict == "approve" && v.Count(SevBlocking)+v.Count(SevShouldFix)+v.Count(SevAskUser) > 0 {
		return errors.New("approve can't carry a blocking, should_fix or ask_user finding")
	}
	if v.Verdict == "approve" && len(v.Coverage.Unreviewed) > 0 {
		return errors.New("approve can't leave paths unreviewed")
	}
	if v.Verdict == "approve" && len(v.Coverage.Reviewed) == 0 {
		return errors.New("approve needs at least one reviewed path")
	}
	return nil
}

// verdictBlocks is the text of each verdict block in s.
func verdictBlocks(s string) ([]string, error) {
	var out, cur []string
	open := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case !open && line == "```"+PRVerdictFence:
			open, cur = true, nil
		case open && line == "```":
			out, open = append(out, strings.TrimSpace(strings.Join(cur, "\n"))), false
		case open:
			cur = append(cur, line)
		}
	}
	if open {
		return nil, errors.New("malformed verdict block: it never closes with a line of exactly ```")
	}
	return out, nil
}

// Every key a schema 1 block may hold, by object.
var (
	verdictKeys  = []string{"schema", "head_sha", "base_sha", "verdict", "intent", "risk", "findings", "coverage"}
	riskKeys     = []string{"level", "reason"}
	findingKeys  = []string{"severity", "where", "text", "confidence"}
	coverageKeys = []string{"reviewed", "unreviewed"}
)

// exactKeys refuses any key, at any level of the block, that isn't spelled
// exactly as the schema has it.
func exactKeys(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := keysIn("the block", top, verdictKeys); err != nil {
		return err
	}
	for name, keys := range map[string][]string{"risk": riskKeys, "coverage": coverageKeys} {
		if err := objectKeys(name, top[name], keys); err != nil {
			return err
		}
	}
	// checkPRVerdict reads a coverage list left out as empty, and a null
	// decodes the same, so refuse the null here.
	var coverage map[string]json.RawMessage
	if c := top["coverage"]; c != nil && json.Unmarshal(c, &coverage) == nil {
		for _, k := range coverageKeys {
			if string(coverage[k]) == "null" {
				return fmt.Errorf("coverage %s is null; pass [] for none", k)
			}
		}
	}
	var findings []json.RawMessage
	if f := top["findings"]; f != nil && string(f) != "null" {
		if err := json.Unmarshal(f, &findings); err != nil {
			return fmt.Errorf("findings: %v", err)
		}
	}
	for i, f := range findings {
		if err := objectKeys(fmt.Sprintf("finding %d", i+1), f, findingKeys); err != nil {
			return err
		}
	}
	return nil
}

func objectKeys(name string, raw json.RawMessage, keys []string) error {
	if raw == nil || string(raw) == "null" {
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%s: %v", name, err)
	}
	return keysIn(name, m, keys)
}

func keysIn(name string, m map[string]json.RawMessage, keys []string) error {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("%s has unknown key %q", name, k)
		}
	}
	return nil
}

// PRVerdictJSONSchema is the JSON Schema of a schema 1 verdict block, as the
// pack contract publishes it. A block it accepts, with unique keys and
// integer literals, ParsePRVerdict accepts too when its head_sha is the
// reviewed head.
//
//go:embed prverdict.schema.json
var PRVerdictJSONSchema []byte
