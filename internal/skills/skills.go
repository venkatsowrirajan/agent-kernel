// Package skills pins the version of the software-factory-skills pack that
// workers load. A pin names a tag of the pack's repo and the commit it points
// at. Each pinned version is cloned once into AK_HOME/skills/<tag>-<sha12>, and a
// lane keeps the version it first launched with.
package skills

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter/term"
	"github.com/venkatsowrirajan/agent-kernel/internal/gitenv"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// DefaultRepo is the pack's repo when a pin names none.
const DefaultRepo = "https://github.com/venkatsowrirajan/software-factory-skills"

// MetaKey holds the current pin in meta, as JSON.
const MetaKey = "skills_pin"

// Reviewer presence is recorded at pin time. Empty means an older pin did
// not record it, so the clone must still be inspected.
const (
	ReviewerPresent = "present"
	ReviewerAbsent  = "absent"
)

// Pin is a tag of the pack's repo and the commit it pointed at when pinned.
// Path is the pack's dir in the repo, slash-separated, and "" for the
// repo's root, as every pin from before paths has.
type Pin struct {
	Repo     string `json:"repo"`
	Tag      string `json:"tag"`
	SHA      string `json:"sha"`
	Path     string `json:"path,omitempty"`
	Reviewer string `json:"reviewer,omitempty"`
}

// Version is how a lane records the pin: tag@sha.
func (p Pin) Version() string { return p.Tag + "@" + p.SHA }

// ParseVersion splits a lane's tag@sha.
func ParseVersion(v string) (tag, sha string, ok bool) {
	tag, sha, ok = strings.Cut(v, "@")
	return tag, sha, ok && tag != "" && sha != ""
}

// Short is a lane's version as people read it, tag@sha7, or none.
func Short(v string) string {
	tag, sha, ok := ParseVersion(v)
	if !ok {
		return "none"
	}
	return tag + "@" + sha[:min(7, len(sha))]
}

// Dir is where a version's clone lives: its tag and the start of its
// commit, so two versions of one tag, from two repos say, each keep their own.
func Dir(home string, p Pin) string {
	return filepath.Join(home, "skills", p.Tag+"-"+p.SHA[:min(12, len(p.SHA))])
}

// PackRoot is where p's pack lives in its clone: Dir, or its Path under Dir.
// Every reader of the pack's files starts here. Check and Ensure refuse a
// Path that isn't a plain dir of the clone.
func PackRoot(home string, p Pin) string {
	return filepath.Join(Dir(home, p), filepath.FromSlash(p.Path))
}

// checkedPackRoot is PackRoot once p.Path is a plain relative path and each
// dir along it is a dir, not a symlink, in the clone at dir.
func checkedPackRoot(dir string, p Pin) (string, error) {
	if p.Path == "" {
		return dir, nil
	}
	if err := checkPath(p.Path); err != nil {
		return "", err
	}
	at := dir
	for _, e := range strings.Split(p.Path, "/") {
		at = filepath.Join(at, e)
		fi, err := os.Lstat(at)
		switch {
		case os.IsNotExist(err):
			return "", fmt.Errorf("path %q isn't in tag %s", p.Path, p.Tag)
		case err != nil:
			return "", err
		case fi.Mode()&os.ModeSymlink != 0:
			return "", fmt.Errorf("path %q in tag %s is a symlink, and the pack must be a plain dir", p.Path, p.Tag)
		case !fi.IsDir():
			return "", fmt.Errorf("path %q in tag %s isn't a dir", p.Path, p.Tag)
		}
	}
	return at, nil
}

// checkPath keeps a pin's path to plain names joined by slashes, so it
// can't climb out of the clone or into its .git.
func checkPath(path string) error {
	if path == "" {
		return nil
	}
	for _, e := range strings.Split(path, "/") {
		if !tagName.MatchString(e) {
			return fmt.Errorf("path %q isn't a plain relative path: name the pack's dir in the repo, such as apps/factory", path)
		}
	}
	return nil
}

// LanePin is the pack lane l recorded at its first launch, ok false when it
// recorded none. A lane from before repos were recorded came from
// DefaultRepo, and one from before paths loaded the repo's root.
func LanePin(l *store.Lane) (p Pin, ok bool) {
	tag, sha, ok := ParseVersion(l.Skills)
	if !ok {
		return Pin{}, false
	}
	repo := l.SkillsRepo
	if repo == "" {
		repo = DefaultRepo
	}
	return Pin{Repo: repo, Tag: tag, SHA: sha, Path: l.SkillsPath}, true
}

// LaneRole selects and validates the role a lane loads from a checked clone.
// Legacy pins with no valid reviewer return no role for report and review
// lanes. requireReviewer preserves a reviewer version recorded by an earlier run.
func LaneRole(home string, p Pin, kind string, requireReviewer bool) (string, error) {
	role := KindRole(kind)
	if role == "" {
		return "", nil
	}
	reviewer := p.Reviewer
	if requireReviewer {
		reviewer = ReviewerPresent
	}
	dir, err := checkedPackRoot(Dir(home, p), p)
	if err != nil {
		return "", unavailable(p, err)
	}
	if role == RoleReview {
		if reviewer == ReviewerAbsent {
			return "", nil
		}
		has, err := HasRole(dir, role)
		if err != nil {
			return "", unavailable(p, err)
		}
		if !has && reviewer != ReviewerPresent {
			return "", nil
		}
	}
	if err := validateRole(dir, p.Tag, role); err != nil {
		var invalid invalidPluginError
		if role == RoleReview && reviewer == "" && errors.As(err, &invalid) {
			return "", nil
		}
		return "", unavailable(p, err)
	}
	return role, nil
}

// LaneDir builds the plugin a lane's run loads into runDir/PackDir and
// returns its path, or "" when the lane loads no pack.
func LaneDir(home string, p Pin, kind string, requireReviewer bool, runDir string) (string, error) {
	role, err := LaneRole(home, p, kind, requireReviewer)
	if err != nil || role == "" {
		return "", err
	}
	dst := filepath.Join(runDir, PackDir)
	return dst, Build(home, p, role, dst)
}

// PRReviewDir is LaneDir for a report lane the kernel started on a followed
// PR's new head. It loads the pack's RolePRReview when the pack has it, and
// else the role a captain's PR report loads.
func PRReviewDir(home string, p Pin, requireReviewer bool, runDir string) (string, error) {
	role, err := LaneRole(home, p, lane.KindReport, requireReviewer)
	if err != nil || role == "" {
		return "", err
	}
	has, err := HasRole(PackRoot(home, p), RolePRReview)
	if err != nil {
		return "", unavailable(p, err)
	}
	if has {
		role = RolePRReview
	}
	dst := filepath.Join(runDir, PackDir)
	return dst, Build(home, p, role, dst)
}

// Current reads the pin; ok is false when none is set.
func Current(q store.Q) (p Pin, ok bool, err error) {
	v, ok, err := store.MetaValue(q, MetaKey)
	if err != nil || !ok {
		return p, false, err
	}
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return p, false, fmt.Errorf("meta %s: %w", MetaKey, err)
	}
	return p, true, nil
}

// tagName keeps a tag to one plain path element.
var tagName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// PinTag is Fetch of the repo's root, then Save.
func PinTag(q store.Q, home, repo, tag string) (Pin, error) {
	p, err := Fetch(home, repo, "", tag)
	if err != nil {
		return Pin{}, err
	}
	return p, Save(q, p)
}

// Fetch resolves tag in repo ("" is DefaultRepo), clones it if this home has
// no clone yet and checks the pack at path in it ("" is the repo's root)
// holds the dev role. It saves nothing.
func Fetch(home, repo, path, tag string) (Pin, error) {
	if repo == "" {
		repo = DefaultRepo
	}
	if !tagName.MatchString(tag) || strings.Contains(tag, "..") {
		return Pin{}, fmt.Errorf("tag %q isn't a plain tag name", tag)
	}
	if err := checkPath(path); err != nil {
		return Pin{}, err
	}
	repo, err := absRepo(repo)
	if err != nil {
		return Pin{}, err
	}
	sha, err := resolve(repo, tag)
	if err != nil {
		return Pin{}, err
	}
	p := Pin{Repo: repo, Tag: tag, SHA: sha, Path: path}
	if err := ensure(context.Background(), home, p, true); err != nil {
		return Pin{}, err
	}
	p.Reviewer = ReviewerAbsent
	if has, err := HasRole(PackRoot(home, p), RoleReview); err != nil {
		return Pin{}, err
	} else if has {
		p.Reviewer = ReviewerPresent
	}
	return p, nil
}

// absRepo makes a local repo path absolute, since the supervisor runs git in
// another dir. A URL or an scp-style host:path stays as given.
func absRepo(repo string) (string, error) {
	if strings.Contains(repo, "://") {
		return repo, nil
	}
	if colon := strings.IndexByte(repo, ':'); colon > 0 {
		if slash := strings.IndexByte(repo, '/'); slash < 0 || colon < slash {
			return repo, nil
		}
	}
	return filepath.Abs(repo)
}

// Save makes p the pin.
func Save(q store.Q, p Pin) error {
	b, _ := json.Marshal(p)
	return store.SetMeta(q, MetaKey, string(b))
}

// Unpin clears the pin and returns the one it cleared; ok is false when none
// was set. Clones stay, since lanes that launched with them keep them.
func Unpin(q store.Q) (p Pin, ok bool, err error) {
	if p, ok, err = Current(q); err != nil || !ok {
		return p, ok, err
	}
	return p, true, store.ClearMeta(q, MetaKey)
}

// Check confirms p's clone holds its unchanged commit without touching the network.
// missing is true when there is no clone, which Ensure makes.
func Check(home string, p Pin) (missing bool, err error) {
	dir := Dir(home, p)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return true, nil
	} else if err != nil {
		return false, unavailable(p, err)
	}
	return false, unavailable(p, check(context.Background(), dir, p, false))
}

// Ensure makes sure p's commit is cloned at Dir(home, p), cloning it again
// if the dir is gone.
func Ensure(ctx context.Context, home string, p Pin) error {
	return unavailable(p, ensure(ctx, home, p, false))
}

func unavailable(p Pin, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("skills %s unavailable: %w", Short(p.Version()), err)
}

// ensure clones p if its dir is missing. A pin clones the tag it just
// resolved, and a clone made again for a lane fetches the recorded commit, so
// it works after the tag is gone.
func ensure(ctx context.Context, home string, p Pin, byTag bool) error {
	dir := Dir(home, p)
	if _, err := os.Stat(dir); err == nil {
		return check(ctx, dir, p, byTag)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dir), "."+p.Tag+".tmp-"+randHex())
	defer os.RemoveAll(tmp)
	clone := cloneCommit
	if byTag {
		clone = cloneTag
	}
	if err := clone(ctx, tmp, p); err != nil {
		return err
	}
	// The clone may come from a repo other than the one pinned, so trust
	// only the commit it holds.
	if head, err := runCtx(ctx, tmp, "rev-parse", "HEAD"); err != nil {
		return err
	} else if head != p.SHA {
		return fmt.Errorf("the clone of %s holds commit %s, not %s", p.Repo, head, p.SHA)
	}
	if byTag {
		pack, err := checkedPackRoot(tmp, p)
		if err != nil {
			return err
		}
		if err := validate(pack, p.Tag); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another process cloned it first.
		if _, serr := os.Stat(dir); serr == nil {
			return check(ctx, dir, p, byTag)
		}
		return err
	}
	return nil
}

// cloneTag clones p's tag, and fetches p's commit if the tag moved since.
func cloneTag(ctx context.Context, tmp string, p Pin) error {
	if _, err := runCtx(ctx, "", "clone", "--quiet", "--depth", "1", "--branch", p.Tag, "-c", "advice.detachedHead=false",
		p.Repo, tmp); err != nil {
		return err
	}
	head, err := runCtx(ctx, tmp, "rev-parse", "HEAD")
	if err != nil || head == p.SHA {
		return err
	}
	if _, err := runCtx(ctx, tmp, "fetch", "--quiet", "--depth", "1", "origin", p.SHA); err != nil {
		return fmt.Errorf("%s now points at %s, and commit %s can't be fetched: %w", p.Tag, head, p.SHA, err)
	}
	_, err = runCtx(ctx, tmp, "checkout", "--quiet", "--detach", p.SHA)
	return err
}

// cloneCommit fetches p's commit by its sha and checks it out. A server that
// won't serve a commit by sha gets a fetch of its branches and tags instead.
func cloneCommit(ctx context.Context, tmp string, p Pin) error {
	if _, err := runCtx(ctx, "", "init", "--quiet", tmp); err != nil {
		return err
	}
	if _, err := runCtx(ctx, tmp, "remote", "add", "origin", p.Repo); err != nil {
		return err
	}
	if _, err := runCtx(ctx, tmp, "fetch", "--quiet", "--depth", "1", "origin", p.SHA); err != nil {
		if _, ferr := runCtx(ctx, tmp, "fetch", "--quiet", "--tags", "origin"); ferr != nil {
			return fmt.Errorf("commit %s can't be fetched from %s: %w", p.SHA, p.Repo, err)
		}
	}
	_, err := runCtx(ctx, tmp, "checkout", "--quiet", "--detach", p.SHA)
	return err
}

// check confirms an existing clone holds p's commit, with nothing changed,
// added or left in its tree, and that p's path is a plain dir in it.
// Pinning also validates both lane roles. Launches
// validate only the selected role, after any shared clone job finishes.
func check(ctx context.Context, dir string, p Pin, pinning bool) error {
	head, err := runCtx(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if head != p.SHA {
		return fmt.Errorf("%s holds commit %s, not %s: move the dir aside, and the next launch clones it again", dir, head, p.SHA)
	}
	st, err := runCtx(ctx, dir, "status", "--porcelain", "--ignored", "--untracked-files=all")
	if err != nil {
		return err
	}
	if st != "" {
		files := strings.Split(st, "\n")
		more := ""
		if len(files) > 3 {
			files, more = files[:3], fmt.Sprintf(" and %d more", len(files)-3)
		}
		return fmt.Errorf("%s has changes in its tree (%s%s). Workers load these files, so the kernel won't use "+
			"or replace them: move the dir aside, and the next launch clones it again", dir, strings.Join(files, ", "), more)
	}
	pack, err := checkedPackRoot(dir, p)
	if err != nil || !pinning {
		return err
	}
	return validate(pack, p.Tag)
}

// validate requires the pack at dir to have a contract version the kernel
// supports and the dev role, checks the review role when present, and
// checks the shape of a graph whose version the kernel knows and that it
// names one start skill for each trigger.
func validate(dir, tag string) error {
	if _, err := ReadContract(dir); err != nil {
		return fmt.Errorf("tag %s: %w", tag, err)
	}
	if err := validateRole(dir, tag, RoleDev); err != nil {
		return err
	}
	if _, _, err := PackStarts(dir); err != nil {
		return fmt.Errorf("tag %s: %w", tag, err)
	}
	if has, err := HasRole(dir, RoleReview); err != nil || !has {
		return err
	}
	return validateRole(dir, tag, RoleReview)
}

type invalidPluginError string

func (e invalidPluginError) Error() string { return string(e) }

// resolve finds the commit tag points at in repo, peeling an annotated tag.
func resolve(repo, tag string) (string, error) {
	out, err := run("", "ls-remote", "--tags", repo, "refs/tags/"+tag, "refs/tags/"+tag+"^{}")
	if err != nil {
		return "", err
	}
	var sha string
	for _, line := range strings.Split(out, "\n") {
		id, ref, _ := strings.Cut(line, "\t")
		switch ref {
		case "refs/tags/" + tag + "^{}":
			return id, nil
		case "refs/tags/" + tag:
			sha = id
		}
	}
	if sha == "" {
		return "", fmt.Errorf("no tag %s in %s", tag, repo)
	}
	return sha, nil
}

var gitTimeout = 2 * time.Minute

// run runs git without the repo variables a hook may have set and without
// prompting, and returns its trimmed output, or its output in the error.
func run(dir string, args ...string) (string, error) {
	return runCtx(context.Background(), dir, args...)
}

func runCtx(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	// A cancel or timeout kills git's whole group: a transport child left
	// holding the output pipe would otherwise keep Wait blocked.
	cmd := term.Bounded(ctx, "git", args...)
	cmd.Env = append(gitenv.Without(os.Environ(), gitenv.RepoVars()), "GIT_TERMINAL_PROMPT=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New("git " + args[0] + ": " + msg)
	}
	return strings.TrimSpace(out.String()), nil
}

func randHex() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}
