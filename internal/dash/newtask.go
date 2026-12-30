package dash

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/supervisor"
)

// SubmitFunc queues a new lane from the page header's New task form. ak
// dash wires it to captain.Service.SubmitDash, so a page submit runs
// submit_task's own checks. ev is the submit's event.
type SubmitFunc func(nonce string, c supervisor.Command) (laneID string, ev int64, err error)

// MaxTaskBody bounds the New task form, which carries the task's text.
const MaxTaskBody = 256 << 10

// TaskOff is why the New task form is off, "" when it's on. It's off for
// the same reasons as the lane buttons, since a supervisor that doesn't
// check the guards doesn't know the dashboard's events either.
func (v View) TaskOff() string {
	if !v.Submit {
		return "This ak dash can't start tasks."
	}
	return v.readOff()
}

// newTask queues a lane through Config.Submit and answers 303 to the
// submit's event, as a lane action does. Repo, kind and task come from the
// form, and so does the workspace the page's filter is on, which the lane
// goes in over its repo's home. Title, harness, model and checks take the repo's settings, and an
// empty title takes the task's first line. A refusal answers 409 with the
// kernel's reason.
func (s *Server) newTask(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Submit == nil {
		http.Error(w, "this ak dash can't start tasks", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxTaskBody)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f := r.PostForm
	// A retry of a submit whose reply was lost finds its event here, before
	// any refusal below could say it wasn't sent.
	switch id, err := s.queued(supervisor.DashDedupKey(supervisor.CmdSubmit, "", f.Get("nonce"))); {
	case err != nil:
		// Not a refusal: the submit may have queued, so the page keeps its
		// nonce and a retry still finds the one event.
		http.Error(w, "Not sure it was submitted: ak dash couldn't check ak.db for it. Try again.",
			http.StatusInternalServerError)
		return
	case id != 0:
		http.Redirect(w, r, "/events/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
		return
	}
	if why := s.view(&tabs[0], r).TaskOff(); why != "" {
		refuse(w, "Not submitted: the New task form is off. "+why)
		return
	}
	c := supervisor.Command{Repo: f.Get("repo"), Kind: f.Get("kind"), Task: f.Get("task"), Workspace: f.Get("workspace")}
	if err := s.review(&c); err != nil {
		refuse(w, "Not submitted: "+err.Error())
		return
	}
	_, ev, err := s.cfg.Submit(f.Get("nonce"), c)
	if err != nil {
		why := err.Error()
		if rest, ok := strings.CutPrefix(why, "not submitted"); ok {
			why = strings.TrimLeft(rest, ":, ")
		}
		refuse(w, "Not submitted: "+why)
		return
	}
	s.wakeRun()
	http.Redirect(w, r, "/events/"+strconv.FormatInt(ev, 10), http.StatusSeeOther)
}

// KindReview is the New task form's "Review a PR" kind. It submits a report
// lane with Command.PR set, as submit_task does for a review, so the kernel
// runs the factory-reviewer review of the PR's head.
const KindReview = "review"

// prRef matches one PR named in a task: its link, "PR 489", "PR #489",
// "pull request 489" or "#489". static/dash.js keeps a copy for the form's
// preview line.
var prRef = regexp.MustCompile(`(?i)https?://[^\s<>]+/pull/\d+/?|\b(?:pr|pull request)\s*#?\d+\b|#\d+\b`)

// reviewAsk matches a task that only asks for a review of one PR, such as
// "Review PR 489" or "please review <link>". static/dash.js keeps a copy.
var reviewAsk = regexp.MustCompile(`(?i)^\s*(?:please\s+)?review\s+(?:this\s+pr:?\s+)?(` + prRef.String() + `)\s*[.!]?\s*$`)

// onePR returns the one PR task names, as a number or link for
// supervisor.ParsePR. ok is false when it names none or several.
func onePR(task string) (ref string, ok bool) {
	t := strings.TrimSpace(task)
	if _, err := strconv.Atoi(t); err == nil {
		return t, true
	}
	refs := prRef.FindAllString(t, 2)
	if len(refs) != 1 {
		return "", false
	}
	return prArg(refs[0]), true
}

// prArg turns a matched PR reference into what supervisor.ParsePR reads.
func prArg(ref string) string {
	if strings.Contains(ref, "://") {
		return strings.TrimSuffix(ref, "/")
	}
	return prNum.FindString(ref)
}

var prNum = regexp.MustCompile(`\d+$`)

// review turns a New task submit that reviews a PR into the review
// submit_task starts: a report lane with Command.PR set. With the Review a
// PR kind the task must name one PR on the repo's origin. A dev or report
// task that only asks for a review of one PR on the origin becomes that
// review too. Any other task, such as one naming two PRs, one on another
// repo or one with more to do, goes as typed.
func (s *Server) review(c *supervisor.Command) error {
	if c.Kind != KindReview {
		m := reviewAsk.FindStringSubmatch(c.Task)
		if m == nil {
			return nil
		}
		if n, err := s.parsePR(c.Repo, prArg(m[1])); err == nil {
			c.Kind, c.PR = lane.KindReport, n
		}
		return nil
	}
	ref, ok := onePR(c.Task)
	if !ok {
		return errors.New("name the one PR to review, by its number or link")
	}
	n, err := s.parsePR(c.Repo, ref)
	if err != nil {
		return err
	}
	c.Kind, c.PR = lane.KindReport, n
	// A task that is only the PR still names what the lane does.
	if t := strings.TrimSpace(c.Task); t == ref || strings.TrimSpace(prRef.ReplaceAllString(t, "")) == "" {
		c.Task = fmt.Sprintf("Review PR #%d.", n)
		if strings.Contains(t, "://") {
			c.Task = "Review " + t
		}
	}
	return nil
}

// parsePR reads ref as supervisor.ParsePR does for submit_task, against
// the origin of the checkout repo names.
func (s *Server) parsePR(repo, ref string) (int, error) {
	dir := repo
	if ro, _ := s.reader(); ro != nil {
		dir = supervisor.RepoDir(ro.DB, repo)
	}
	return supervisor.ParsePR(ref, dir)
}
