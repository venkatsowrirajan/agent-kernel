// Package skillstest makes skills pack repos for tests. Only tests import it.
package skillstest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Repo makes a skills pack repo in a temp dir. Its annotated tag good holds a
// dev role with the skill implement in the factory-worker plugin, and its
// tag bare holds no pack. It returns the repo's file URL and good's commit.
func Repo(t testing.TB) (url, sha string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "README.md"), "skills\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "no pack")
	git(t, repo, "tag", "bare")
	write(t, filepath.Join(repo, "registry.json"), devRegistry)
	write(t, filepath.Join(repo, "plugins", "factory-worker", "skills", "implement", "SKILL.md"),
		"---\nname: implement\ndescription: write the code\n---\nDo it.\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "pack")
	git(t, repo, "tag", "-a", "-m", "good", "good")
	return "file://" + repo, git(t, repo, "rev-parse", "HEAD")
}

// devRegistry is Repo's registry.json: a dev role with implement.
const devRegistry = `{"skills": [{"name": "implement", "plugin": "factory-worker"}],
  "roles": {"dev": {"skills": ["implement"]}}}`

// reviewerRegistry is ReviewerRepo's registry.json: devRegistry and a
// review role with review and review-pr.
const reviewerRegistry = `{"skills": [{"name": "implement", "plugin": "factory-worker"},
    {"name": "review", "plugin": "factory-reviewer"}, {"name": "review-pr", "plugin": "factory-reviewer"}],
  "roles": {"dev": {"skills": ["implement"]}, "review": {"skills": ["review", "review-pr"]}}}`

// ReviewerRepo adds a review role with the skills review and review-pr, in
// the factory-reviewer plugin, to Repo, tagged reviewer.
func ReviewerRepo(t testing.TB) (url, sha string) {
	t.Helper()
	url, _ = Repo(t)
	repo := strings.TrimPrefix(url, "file://")
	write(t, filepath.Join(repo, "registry.json"), reviewerRegistry)
	write(t, filepath.Join(repo, "plugins", "factory-reviewer", "skills", "review", "SKILL.md"),
		"---\nname: review\ndescription: review the code\n---\nReview it.\n")
	write(t, filepath.Join(repo, "plugins", "factory-reviewer", "skills", "review-pr", "SKILL.md"),
		"---\nname: review-pr\ndescription: review a PR\n---\nReview the PR.\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "reviewer pack")
	git(t, repo, "tag", "reviewer")
	return url, git(t, repo, "rev-parse", "HEAD")
}

// OddRepo adds tag odd to Repo. Its dev role adds the skill pr-fix, and its
// implement dir whose SKILL.md names the skill write-code.
// The pack is valid, so it reaches a lane's built plugin, but implement
// isn't the skill its dir says.
func OddRepo(t testing.TB) (url, sha string) {
	t.Helper()
	url, _ = Repo(t)
	repo := strings.TrimPrefix(url, "file://")
	skills := filepath.Join(repo, "plugins", "factory-worker", "skills")
	write(t, filepath.Join(repo, "registry.json"), `{"skills": [{"name": "implement", "plugin": "factory-worker"},
    {"name": "pr-fix", "plugin": "factory-worker"}], "roles": {"dev": {"skills": ["implement", "pr-fix"]}}}`)
	write(t, filepath.Join(skills, "implement", "SKILL.md"), "---\nname: write-code\ndescription: write the code\n---\nDo it.\n")
	write(t, filepath.Join(skills, "pr-fix", "SKILL.md"), "---\nname: pr-fix\ndescription: fix the PR\n---\nFix it.\n")
	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-qm", "odd pack")
	git(t, repo, "tag", "odd")
	return url, git(t, repo, "rev-parse", "HEAD")
}

// UnfinishedReviewerRepo adds a malformed reviewer skill, tagged wip.
func UnfinishedReviewerRepo(t testing.TB) (url, sha string) {
	t.Helper()
	url, _ = ReviewerRepo(t)
	repo := strings.TrimPrefix(url, "file://")
	write(t, filepath.Join(repo, "plugins", "factory-reviewer", "skills", "review", "SKILL.md"),
		"---\nname: review\n---\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "unfinished reviewer")
	git(t, repo, "tag", "wip")
	return url, git(t, repo, "rev-parse", "HEAD")
}

// Registry is a roles pack's registry.json with a version 1 skill graph,
// in the shape software-factory-skills PR 52 lands: a cap of 4, and
// review's changes going to implement before delivery and to pr-fix on a
// delivered PR. Each skill that starts runs names its entry trigger, and
// implement's default move goes to review. diagnostic-reasoning lists its
// guarded move before its default.
const Registry = `{"schema": 1,
  "graph": {"version": 1, "limit": 4, "on_limit": "ask_user"},
  "skills": [
    {"name": "implement", "plugin": "factory-worker", "entry": {"on": ["clear_change"]}, "outcomes": ["done"],
     "next": [{"to": "review", "default": true}, {"to": "end"}]},
    {"name": "pr-fix", "plugin": "factory-worker", "entry": {"on": ["pr_review_comments", "pr_ci_failure", "pr_conflict"]},
     "outcomes": ["done"], "next": [{"to": "end", "default": true}]},
    {"name": "plan", "plugin": "factory-captain", "outcomes": ["done", "split"],
     "next": [{"to": "implement", "default": true}, {"to": "to-tickets", "on": "split"}]},
    {"name": "diagnostic-reasoning", "plugin": "factory-captain", "outcomes": ["done"],
     "next": [{"to": "implement", "guard": "user"}, {"to": "user", "default": true}]},
    {"name": "review", "plugin": "factory-reviewer", "outcomes": ["approve", "changes", "ask_user"],
     "next": [
       {"to": "end", "on": "approve"},
       {"to": "plan", "on": "changes", "guard": "user"},
       {"to": "implement", "on": "changes", "when": "undelivered", "default": true, "loop": true},
       {"to": "pr-fix", "on": "changes", "when": "delivered", "default": true, "loop": true},
       {"to": "user", "on": "ask_user"}
     ]},
    {"name": "review-pr", "plugin": "factory-reviewer", "entry": {"on": ["pr_review"]}, "next": [{"to": "end"}]}
  ],
  "roles": {"dev": {"skills": ["implement", "pr-fix"]}, "review": {"skills": ["review", "review-pr"]}}}`

// Renamed is a roles pack's registry.json whose skills have other names
// than the kernel's built-in start map: build, fix-pr, check and
// pr-review. Its graph names them by entry trigger, so every run starts
// with a skill only the graph can name.
const Renamed = `{"contract": 1,
  "graph": {"version": 1, "limit": 4},
  "skills": [
    {"name": "build", "entry": {"on": ["clear_change"]}, "next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "fix-pr", "entry": {"on": ["pr_review_comments", "pr_ci_failure", "pr_conflict"]},
     "next": [{"to": "check", "default": true}, {"to": "end"}]},
    {"name": "check", "next": [
       {"to": "end", "on": "approve"},
       {"to": "build", "on": "changes", "when": "undelivered", "default": true, "loop": true},
       {"to": "fix-pr", "on": "changes", "when": "delivered", "default": true, "loop": true}
     ]},
    {"name": "pr-review", "entry": {"on": ["pr_review"]}, "next": [{"to": "end"}]}
  ],
  "roles": {"dev": {"skills": ["build", "fix-pr"]}, "review": {"skills": ["check", "pr-review"]}}}`

// WritePack writes a roles pack into dir: registry as its registry.json,
// and a SKILL.md for each of implement, pr-fix, review and review-pr, and
// for each skill a role in registry names.
func WritePack(t testing.TB, dir, registry string) {
	t.Helper()
	write(t, filepath.Join(dir, "registry.json"), registry)
	names := []string{"implement", "pr-fix", "review", "review-pr"}
	var reg struct {
		Roles map[string]struct{ Skills []string }
	}
	if json.Unmarshal([]byte(registry), &reg) == nil {
		for _, r := range reg.Roles {
			for _, name := range r.Skills {
				if !slices.Contains(names, name) && filepath.Base(name) == name && name != "" && name != "." && name != ".." {
					names = append(names, name)
				}
			}
		}
	}
	for _, name := range names {
		write(t, filepath.Join(dir, "skills", name, "SKILL.md"), "---\nname: "+name+"\ndescription: "+name+" it\n---\nDo it.\n")
	}
}

// GraphRepo makes a skills pack repo whose tag graph holds WritePack's
// pack with registry. It returns the repo's file URL and the tag's commit.
func GraphRepo(t testing.TB, registry string) (url, sha string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	WritePack(t, repo, registry)
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "graph pack")
	git(t, repo, "tag", "graph")
	return "file://" + repo, git(t, repo, "rev-parse", "HEAD")
}

// RolesRegistry is a roles pack's registry.json with the dev, review and
// captain roles, in the shape of v0.4.1: clarify only in the captain role.
const RolesRegistry = `{"schema": 1,
  "skills": [{"name": "implement"}, {"name": "pr-fix"}, {"name": "review"}, {"name": "review-pr"}, {"name": "clarify"}],
  "roles": {"dev": {"skills": ["implement", "pr-fix"]}, "review": {"skills": ["review", "review-pr"]},
    "captain": {"skills": ["clarify"], "entry": {}}}}`

// NoReviewRegistry is RolesRegistry with no review role, as a pack whose
// report lanes load no reviewer.
const NoReviewRegistry = `{"schema": 1,
  "skills": [{"name": "implement"}, {"name": "pr-fix"}, {"name": "clarify"}],
  "roles": {"dev": {"skills": ["implement", "pr-fix"]}, "captain": {"skills": ["clarify"], "entry": {}}}}`

// RolesRepo makes a skills pack repo whose tag roles holds registry, such
// as RolesRegistry, and a SKILL.md for each of RolesRegistry's skills. It
// returns the repo's file URL and the tag's commit.
func RolesRepo(t testing.TB, registry string) (url, sha string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "registry.json"), registry)
	for _, name := range []string{"implement", "pr-fix", "review", "review-pr", "clarify"} {
		write(t, filepath.Join(repo, "skills", name, "SKILL.md"), "---\nname: "+name+"\ndescription: "+name+" it\n---\nDo it.\n")
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "roles pack")
	git(t, repo, "tag", "roles")
	return "file://" + repo, git(t, repo, "rev-parse", "HEAD")
}

func git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t testing.TB, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// CaptainRepo makes a skills pack repo whose tag captain has a dev, a
// review and a captain role. The captain role's skill clarify has a
// references/questions.md. It returns the repo's file URL and the tag's
// commit.
func CaptainRepo(t testing.TB) (url, sha string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	WritePack(t, repo, `{"schema": 1,
  "skills": [{"name": "implement"}, {"name": "pr-fix"}, {"name": "review"}, {"name": "clarify"}],
  "roles": {"dev": {"skills": ["implement", "pr-fix"]}, "review": {"skills": ["review"]},
    "captain": {"skills": ["clarify"]}}}`)
	write(t, filepath.Join(repo, "skills", "clarify", "SKILL.md"),
		"---\nname: clarify\ndescription: pin down what the user wants\n---\nAsk one question at a time.\n")
	write(t, filepath.Join(repo, "skills", "clarify", "references", "questions.md"), "Ask what done looks like.\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "captain pack")
	git(t, repo, "tag", "captain")
	return "file://" + repo, git(t, repo, "rev-parse", "HEAD")
}

// SubdirRepo makes a skills repo whose tag sub holds WritePack's pack with
// Registry under apps/factory, and nothing a pin can load at its root. Next
// to the pack are link, a symlink to apps/factory, and notadir, a file. It
// returns the repo's file URL and the tag's commit.
func SubdirRepo(t testing.TB) (url, sha string) {
	t.Helper()
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	write(t, filepath.Join(repo, "README.md"), "the kernel\n")
	WritePack(t, filepath.Join(repo, "apps", "factory"), Registry)
	write(t, filepath.Join(repo, "notadir"), "a file\n")
	if err := os.Symlink(filepath.Join("apps", "factory"), filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-qm", "pack in a subdir")
	git(t, repo, "tag", "sub")
	return "file://" + repo, git(t, repo, "rev-parse", "HEAD")
}
