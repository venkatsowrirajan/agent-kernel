package supervisor

// The factory's skills pack: which pinned pack a lane loads, the clone that
// readies it off the tick, the role plugin a run loads and the skill it
// starts with. The kernel core sees only the plugin dir and the brief the
// factory's LaunchPlan carries.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/app"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/skills"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// errPinMoved abandons a first launch whose skills pin changed while it
// prepared.
var errPinMoved = &app.Relaunch{Why: "the skills pin changed during the launch"}

// acquirePack readies the clone of the pack l's next run loads, off the
// tick. While it clones, the lane waits without a slot.
func (f *factory) acquirePack(l *store.Lane) error {
	a, ok := f.sv.adapterNamed(l.Harness)
	if !ok {
		return nil // the launch has refused it already
	}
	inc, err := store.MaxIncarnation(f.sv.S.DB, l.ID)
	if err != nil {
		return err
	}
	_, err = f.readyPack(l, a, inc+1)
	return err
}

// readyPack is the pack run inc of l loads, once its clone is ready: an
// *app.Waiting while the clone runs, and a refusal if it failed.
func (f *factory) readyPack(l *store.Lane, a adapter.Adapter, inc int) (lanePack, error) {
	pack, err := f.sv.laneSkills(f.sv.S.DB, l, a, inc)
	if err != nil || pack.version == "" {
		return pack, err
	}
	wait, err := f.sv.skillsReady(l, pack.pin)
	if err != nil {
		return pack, app.Refuse("%s", err.Error())
	}
	if wait {
		return pack, &app.Waiting{Why: skillsWait + pack.version + " to clone"}
	}
	return pack, nil
}

// launchPack builds the plugin dir run r of l loads, "" for none, and the
// skill it starts with, and refuses a review that has no review skill to
// run. record saves the pack on the lane with the run, and abandons the
// launch if the pin moved meanwhile.
func (f *factory) launchPack(l *store.Lane, r app.Run) (dir string, start app.Skill, record app.Change, err error) {
	sv := f.sv
	a, ok := sv.adapterNamed(l.Harness)
	if !ok {
		return "", start, nil, app.Refuse("harness %s is not configured on this supervisor", l.Harness)
	}
	pack, err := f.readyPack(l, a, r.Incarnation)
	if err != nil {
		return "", start, nil, err
	}
	var starts string
	if pack.version != "" {
		if l.PRReviewOf != "" {
			dir, err = skills.PRReviewDir(sv.cfg.Home, pack.pin, l.Skills != "", r.Dir)
		} else if skill := skills.ReportSkill(l); skill != "" {
			dir, err = skills.ReportDir(sv.cfg.Home, pack.pin, skill, r.Dir)
		} else {
			dir, err = skills.LaneDir(sv.cfg.Home, pack.pin, l.Pack, l.Skills != "", r.Dir)
		}
		if err != nil {
			return "", start, nil, app.Refuse("%s", err.Error())
		}
		if dir != "" {
			// The first launch with a pack records the lane's starting
			// skills, and later ones reuse them, so a kernel whose map has
			// changed since doesn't change a lane's. A lane that loaded the
			// pack before they were recorded keeps its old prompt.
			starts = l.SkillsStart
			if l.Skills == "" {
				var warnings []string
				starts, warnings = skills.Record(dir, l, f.packStarts(pack))
				for _, w := range warnings {
					sv.logf("lane %s: skills %s: %s", l.ID, skills.Short(pack.version), w)
				}
			}
			name, note, err := skills.Start(starts, l)
			if err != nil {
				sv.logf("lane %s: no starting skill: %v", l.ID, err)
			}
			if note != "" {
				sv.logGraphOnce(pack.version, "%s", note)
			}
			plugin := skills.PluginName(dir)
			start = app.Skill{Plugin: plugin, Name: name, Call: r.SkillCall(plugin, name)}
		}
	}
	if l.PRReviewOf != "" && dir == "" {
		return "", start, nil, app.Refuse("the kernel's PR reviews run the factory-reviewer skills, but this run has no skills pack; " +
			"pin one with ak skills pin TAG, then retry the review")
	}
	if skill := skills.ReportSkill(l); skill != "" && dir == "" {
		// The pin went away after the submit checked the skill. Launching
		// with no pack would drop the skill without a word.
		return "", start, nil, app.Refuse("this report starts with skill %s, but no skills pack is pinned to load it from; "+
			"pin one with pin_skills (ak skills pin TAG), then retry the lane", skill)
	}
	if l.Pack == lane.KindReview {
		// Every review runs factory-reviewer's review skill, never a review
		// without it.
		var graphWhy string
		if dir != "" && start.Name == "" {
			// A pin from before pinning checked the graph can name no
			// review skill: say which move is missing.
			if _, graph, err := skills.PackStarts(skills.Dir(sv.cfg.Home, pack.pin)); graph && err != nil {
				graphWhy = err.Error()
			}
		}
		if why := reviewPackMissing(a, pack, dir, start.Name, graphWhy, starts == "", l.Skills == "" && r.Incarnation > 1); why != "" {
			return "", start, nil, app.Refuse("%s", why)
		}
	}
	record = func(tx *sql.Tx) error {
		// The pin may have changed while the launch prepared (a login check
		// can take seconds), and the version a lane takes is fixed here.
		if now, err := sv.laneSkills(tx, l, a, r.Incarnation); err != nil {
			return err
		} else if now != pack {
			return errPinMoved
		}
		if dir != "" {
			l.Skills, l.SkillsRepo, l.SkillsStart = pack.version, pack.pin.Repo, starts
		}
		return nil
	}
	return dir, start, record, nil
}

// submitSkill checks a submit's start skill's shape: only a report lane
// takes one. CheckReportSkill checks it against the pinned pack.
func submitSkill(c *Command, kind string) error {
	c.Skill = strings.TrimSpace(c.Skill)
	switch {
	case c.Skill == "":
		return nil
	case kind != lane.KindReport:
		return errors.New("only a report lane takes a start skill; a dev lane starts with the dev role's implement")
	case !skills.ValidName(c.Skill):
		return fmt.Errorf("bad skill %q: name a pack skill, such as clarify", c.Skill)
	}
	return nil
}

// reportStart is the skills_start a report lane submitted with skill keeps
// until its first launch.
func reportStart(skill string) string { return skills.ReportStart(skill) }

// CheckReportSkill checks a report lane's start skill against the pinned
// pack: it must be in a role the kernel builds for a report lane, as
// skills.ReportRole says. The refusal names the pinned version, or
// pin_skills when none is pinned. A pin whose clone is gone passes: the
// launch clones it again and refuses the skill then if it must.
func CheckReportSkill(q store.Q, home, skill string) error {
	p, pinned, err := skills.Current(q)
	if err != nil {
		return err
	}
	if !pinned {
		return fmt.Errorf("skill %s needs a skills pack, and none is pinned; pin one with pin_skills "+
			"(ak skills pin TAG), or submit without skill", skill)
	}
	dir := skills.Dir(home, p)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return nil
	}
	if _, err := skills.ReportRole(dir, skill); err != nil {
		return fmt.Errorf("skills pack %s can't start a report with skill %s: %w", skills.Short(p.Version()), skill, err)
	}
	return nil
}

// packStarts is the start map a lane's first launch with pack records: the
// skills the pack's graph names by trigger, or the built-in map for a pack
// with no graph the kernel reads. Pinning refuses a graph whose triggers
// don't each name one skill, so a pin from before that check falls back to
// the built-in map with a note in the log.
func (f *factory) packStarts(pack lanePack) map[string]string {
	if m := f.sv.cfg.StartSkills; m != nil {
		return m
	}
	m, _, err := skills.PackStarts(skills.Dir(f.sv.cfg.Home, pack.pin))
	if err != nil {
		f.sv.logGraphOnce(pack.version, "the kernel's built-in start skills apply: %v", err)
		return skills.Starts
	}
	return m
}

// lanePack is the skills pack a launch loads; version "" is none.
type lanePack struct {
	version string
	pin     skills.Pin
}

// laneSkills is the pack a lane's launch loads: the version the lane recorded
// at its first run, or else the pin if its kind and harness can load a pack.
// The launch selects the plugin once the clone is ready and records a version
// only if that plugin exists. A refused launch takes the pin again next try.
func (sv *Supervisor) laneSkills(q store.Q, l *store.Lane, a adapter.Adapter, inc int) (lanePack, error) {
	if tag, sha, ok := skills.ParseVersion(l.Skills); ok {
		repo := l.SkillsRepo
		if repo == "" {
			repo = skills.DefaultRepo
		}
		p := skills.Pin{Repo: repo, Tag: tag, SHA: sha}
		return lanePack{l.Skills, p}, nil
	}
	if inc != 1 || l.Skills != "" || skills.KindRole(l.Pack) == "" || !a.Caps().LoadSkills {
		return lanePack{}, nil
	}
	cur, pinned, err := skills.Current(q)
	if err != nil || !pinned {
		return lanePack{}, err
	}
	// A report skill picks its own role, which may not be review.
	if skills.KindRole(l.Pack) == skills.RoleReview && cur.Reviewer == skills.ReviewerAbsent && skills.ReportSkill(l) == "" {
		return lanePack{}, nil
	}
	return lanePack{cur.Version(), cur}, nil
}

// reviewPackLead starts every refusal of a review lane that has no
// factory-reviewer review skill to run.
const reviewPackLead = "review lanes run the factory-reviewer skills, but "

// reviewPackMissing says why a review lane launching with plugin dir (""
// for none) and start skill start has no factory-reviewer review skill to
// run, and how to give it one, or "" when it has one. graphWhy is why the
// pack's skill graph names no review skill, when it says. unrecorded is a lane
// that loaded its pack before lanes recorded start skills, which needs the
// plugin's review skill. packless is a relaunch of a lane whose first run
// loaded no pack, which keeps none.
func reviewPackMissing(a adapter.Adapter, pack lanePack, dir, start, graphWhy string, unrecorded, packless bool) string {
	switch {
	case dir != "":
		if start != "" {
			return ""
		}
		if _, err := os.Stat(filepath.Join(dir, "skills", "review", "SKILL.md")); err == nil && unrecorded {
			return ""
		}
		if graphWhy != "" {
			return reviewPackLead + "the skill graph of the skills pack " + skills.Short(pack.version) + " names no review skill (" +
				graphWhy + "); pin a version whose graph does with ak skills pin TAG, then retry the review"
		}
		return reviewPackLead + "the skills pack " + skills.Short(pack.version) + " has no review skill in its " +
			"review role; pin a version that has one with ak skills pin TAG, then retry the review"
	case packless:
		return reviewPackLead + "this review lane first ran without a skills pack and keeps none; " +
			"it needs a fresh review, so retry the reviewed lane"
	case pack.version != "":
		return reviewPackLead + "the skills pack " + skills.Short(pack.version) + " has no valid " + skills.ReviewerPlugin +
			" review role; pin a version that has one with ak skills pin TAG, then retry the review"
	case !a.Caps().LoadSkills:
		return reviewPackLead + "harness " + a.Name() + " can't load a skills pack; review with a harness that can " +
			"(review_harness), then retry the review"
	}
	return reviewPackLead + "no skills pack with " + skills.ReviewerPlugin + " is pinned; pin one with ak skills pin TAG, " +
		"then retry the review"
}

// skillsJob clones a lost skills pack off the tick, for every queued lane
// waiting on that version.
type skillsJob struct {
	pin    skills.Pin
	lanes  map[string]bool // the queued lanes waiting on it
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// skillsReady checks the clone of p, and clones it again if it is gone. A
// clone can take minutes, so it runs in the background and wait is true until
// it ends: the lane stays queued, and other lanes launch meanwhile. A clone's
// result counts only for the lanes that waited on it.
func (sv *Supervisor) skillsReady(l *store.Lane, p skills.Pin) (wait bool, err error) {
	// Clone jobs share one key even if a lane predates presence metadata.
	p.Reviewer = ""
	// A supervisor shutting down stopped its clones: the lane waits for the
	// next one.
	if sv.runCtx().Err() != nil {
		return true, nil
	}
	// A lane waits on one version: the one it needs now.
	for q, job := range sv.skillsJobs {
		if q != p {
			delete(job.lanes, l.ID)
		}
	}
	if job, ok := sv.skillsJobs[p]; ok {
		select {
		case <-job.done:
			if job.lanes[l.ID] {
				delete(job.lanes, l.ID)
				if len(job.lanes) == 0 {
					delete(sv.skillsJobs, p)
				}
				if job.err != nil {
					return false, job.err
				}
			}
		default:
			job.lanes[l.ID] = true
			return true, nil
		}
	}
	missing, err := skills.Check(sv.cfg.Home, p)
	if !missing {
		return false, err
	}
	ctx, cancel := context.WithCancel(sv.runCtx())
	job := &skillsJob{pin: p, lanes: map[string]bool{l.ID: true}, cancel: cancel, done: make(chan struct{})}
	sv.skillsJobs[p] = job
	sv.logf("lane %s: cloning skills %s again", l.ID, skills.Short(p.Version()))
	home, hook := sv.cfg.Home, sv.beforeClone
	go func() {
		defer close(job.done)
		defer cancel()
		if hook != nil {
			hook(ctx)
		}
		// A stopped clone has no result.
		if err := skills.Ensure(ctx, home, p); ctx.Err() == nil {
			job.err = err
		}
	}()
	return true, nil
}

// cloning reports whether a skills clone lane id waits on still runs.
func (sv *Supervisor) cloning(id string) bool {
	for _, job := range sv.skillsJobs {
		if !job.lanes[id] {
			continue
		}
		select {
		case <-job.done:
		default:
			return true
		}
	}
	return false
}

// sweepSkills drops the lanes that left the queue from the clones they
// waited on. A clone no lane waits on is forgotten at once, and stopped if it
// still runs, so its result never reaches a later launch.
func (sv *Supervisor) sweepSkills(queued []store.Lane) {
	in := map[string]bool{}
	for i := range queued {
		in[queued[i].ID] = true
	}
	for p, job := range sv.skillsJobs {
		for id := range job.lanes {
			if !in[id] {
				delete(job.lanes, id)
			}
		}
		if len(job.lanes) > 0 {
			continue
		}
		delete(sv.skillsJobs, p)
		select {
		case <-job.done:
		default:
			job.cancel()
			sv.skillsStopping = append(sv.skillsStopping, job)
		}
	}
	running := sv.skillsStopping[:0]
	for _, job := range sv.skillsStopping {
		select {
		case <-job.done:
		default:
			running = append(running, job)
		}
	}
	sv.skillsStopping = running
}

// stopSkills stops the clones and waits for them to end.
func (sv *Supervisor) stopSkills() {
	for _, job := range sv.skillsJobs {
		job.cancel()
		<-job.done
	}
	for _, job := range sv.skillsStopping {
		<-job.done
	}
}
