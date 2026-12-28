package dash

import (
	"net/http"
	"strconv"
	"strings"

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
	_, ev, err := s.cfg.Submit(f.Get("nonce"), supervisor.Command{Repo: f.Get("repo"), Kind: f.Get("kind"),
		Task: f.Get("task"), Workspace: f.Get("workspace")})
	if err != nil {
		why := err.Error()
		if rest, ok := strings.CutPrefix(why, "not submitted"); ok {
			why = strings.TrimLeft(rest, ":, ")
		}
		refuse(w, "Not submitted: "+why)
		return
	}
	http.Redirect(w, r, "/events/"+strconv.FormatInt(ev, 10), http.StatusSeeOther)
}
