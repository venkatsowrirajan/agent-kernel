package supervisor

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/housekeep"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/proc"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// Captain commands. The CLI inserts them as events and the supervisor applies
// them, so the captain never writes lane state directly.
const (
	CmdSubmit  = "submit"
	CmdAnswer  = "answer"
	CmdPause   = "pause"
	CmdResume  = "resume"
	CmdCancel  = "cancel"
	CmdRetry   = "retry"
	CmdCleanup = "cleanup"
	CmdDiscard = "discard"
	CmdRedrive = "redrive"
	CmdSteer   = "steer"
	// CmdSetChecks changes a lane's check settings.
	CmdSetChecks = "set_checks"
	// CmdFollow turns following a lane's PR on or off (Command.Follow).
	CmdFollow = "follow"
	// CmdMarkSent records, on the user's word, that an effect left at
	// intent happened (Command.Effect), and settles the dead event that
	// would send it again (Command.Event). It sends nothing.
	CmdMarkSent = "mark_sent"
	// CmdResendNote puts a failed or unknown outbox note (Command.Note) back
	// to be sent. Only the user's word sends a note whose outcome is
	// unknown again, since the command may have delivered it.
	CmdResendNote = "resend_note"
)

type Command struct {
	Title string `json:"title,omitempty"`
	Task  string `json:"task,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Base  string `json:"base,omitempty"`
	// Kind is dev or report; empty means dev.
	Kind string `json:"kind,omitempty"`
	// Delivery is pr, push or local; empty means pr. A report
	// lane takes none.
	Delivery string  `json:"delivery,omitempty"`
	Answer   string  `json:"answer,omitempty"`
	Text     string  `json:"text,omitempty"` // a steer message, or follow's send-back note
	Event    int64   `json:"event,omitempty"`
	Effect   int64   `json:"effect,omitempty"` // mark_sent's effect
	Note     int64   `json:"note,omitempty"`   // resend_note's outbox note
	ReplyIDs []int64 `json:"reply_ids,omitempty"`
	Mandate  string  `json:"mandate,omitempty"`
	// Reason is the one-line reason for an answer the captain gave on its own
	// judgement under the decide away preset.
	Reason  string `json:"reason,omitempty"`
	Session string `json:"session,omitempty"` // captain MCP session; empty for the CLI
	// Checks are the lane's own check commands, over the repo's settings and
	// detection; NoChecks runs none. Auto (set_checks only) drops the lane's
	// own setting. Review is on or off, or (set_checks only) repo for the
	// repo's setting.
	Checks   []string `json:"checks,omitempty"`
	NoChecks bool     `json:"no_checks,omitempty"`
	Auto     bool     `json:"auto,omitempty"`
	Review   string   `json:"review,omitempty"`
	// Harness names the adapter that runs the lane, such as agy; empty means
	// the supervisor's default.
	Harness               string              `json:"harness,omitempty"`
	Model                 string              `json:"model,omitempty"`
	ReviewHarness         string              `json:"review_harness,omitempty"`
	ReviewModel           string              `json:"review_model,omitempty"`
	ReasoningEffort       string              `json:"reasoning_effort,omitempty"`
	ReviewReasoningEffort string              `json:"review_reasoning_effort,omitempty"`
	ReviewModels          []store.ReviewModel `json:"review_models,omitempty"`
	ReviewRounds          int                 `json:"review_rounds,omitempty"`
	// Set flags distinguish clearing a set_checks override from omission.
	ReviewHarnessSet         bool `json:"review_harness_set,omitempty"`
	ReviewModelSet           bool `json:"review_model_set,omitempty"`
	ReviewReasoningEffortSet bool `json:"review_reasoning_effort_set,omitempty"`
	ReviewModelsSet          bool `json:"review_models_set,omitempty"`
	ReviewRoundsSet          bool `json:"review_rounds_set,omitempty"`
	// PR is the number of a PR on the repo's origin for a report lane to
	// review; see store.Lane.PR.
	PR int `json:"pr,omitempty"`
	// Skill is the pack skill a report lane starts with, such as clarify.
	// It picks the role the lane loads; see CheckReportSkill.
	Skill string `json:"skill,omitempty"`
	// Follow is on or off: whether the kernel follows the lane's PR once it
	// delivers it, or (follow) from now on. Empty takes the repo's setting.
	Follow string `json:"follow,omitempty"`
	// ReviewOnly (adopt only) follows the PR, a fork's too, only to review
	// each new head: no worktree, no worker, nothing pushed.
	ReviewOnly bool `json:"review_only,omitempty"`
	// ModelSource and EffortSource are where resolveLaunch found Model and
	// ReasoningEffort. The supervisor sets them, so they never travel.
	ModelSource  string `json:"-"`
	EffortSource string `json:"-"`
	// Decision is the open question the user answered. The supervisor
	// rejects an answer whose question is no longer the lane's open one.
	Decision int64 `json:"decision,omitempty"`
	// AtMove is store.LastMove for the lane when the page rendered. The
	// supervisor rejects a command for a lane that moved since.
	AtMove int64 `json:"at_move,omitempty"`
	// Workspace names the workspace a new lane goes in (ak workspace list),
	// or default, over the repo's home. SessionWorkspace is the workspace of
	// the captain session that submits, 0 for none, and comes after the
	// repo's home. Submit and Adopt resolve them into WorkspaceID, so neither
	// travels.
	Workspace        string `json:"-"`
	SessionWorkspace int64  `json:"-"`
	// WorkspaceID is the new lane's workspace, resolved at submit, so a
	// queued submit keeps it when its repo moves. WorkspaceDefault marks one
	// resolved to default. With neither, the submit came from a client older
	// than workspaces, and the supervisor resolves its workspace from the
	// repo's home when it takes it; see ResolveWorkspace.
	WorkspaceID      int64 `json:"workspace_id,omitempty"`
	WorkspaceDefault bool  `json:"workspace_default,omitempty"`
	// MovesMemory is the repo's notes pending a docs move that a docs lane
	// moves into the repo's docs. When its PR merges, the kernel archives
	// them.
	MovesMemory []int64 `json:"moves_memory,omitempty"`
	// Schedule is the schedule whose slot submits the lane, 0 for none. Only
	// the supervisor sets it, when it fires a slot.
	Schedule int64 `json:"schedule,omitempty"`
}

// SourceDash is the event source of the dashboard's guarded commands.
const SourceDash = "dash"

// DashGuardsVersion is the version of the dashboard guards a leader writes
// to store.DashGuardsMeta.
const DashGuardsVersion = 1

// DashKinds are the commands the dashboard sends.
var DashKinds = []string{CmdAnswer, CmdSteer, CmdPause, CmdResume, CmdCancel, CmdRetry, CmdDiscard, CmdRedrive, CmdFollow,
	CmdMarkSent, CmdPostReview}

// Review settings; see Command.Review.
const (
	ReviewOn   = "on"
	ReviewOff  = "off"
	ReviewRepo = "repo"
)

// VerifyOptions checks and tidies c's check settings. set is true for
// set_checks, which must change something.
func VerifyOptions(c *Command, set bool) error {
	if set && c.ReviewModels != nil {
		c.ReviewModelsSet = true
	}
	if err := ValidateReviewOptions(c.ReviewModels, c.ReviewRounds); err != nil {
		return err
	}
	var cmds []string
	for _, x := range c.Checks {
		if x = strings.TrimSpace(x); x != "" {
			cmds = append(cmds, x)
		}
	}
	c.Checks = cmds
	n := 0
	for _, b := range []bool{len(cmds) > 0, c.NoChecks, c.Auto} {
		if b {
			n++
		}
	}
	switch {
	case n > 1:
		return errors.New("give only one of: check commands, no checks, or auto")
	case c.Auto && !set:
		return errors.New("auto only changes an existing lane's checks")
	case c.Review == ReviewRepo && !set:
		return errors.New("review repo only changes an existing lane's review; leave it out to use the repo's setting")
	case c.Review != "" && c.Review != ReviewOn && c.Review != ReviewOff && c.Review != ReviewRepo:
		return fmt.Errorf("review is on, off or repo, not %q", c.Review)
	case set && n == 0 && c.Review == "" && !hasReviewer(*c) && c.ReviewRounds == 0 && !c.ReviewRoundsSet:
		return errors.New("nothing to change: give check commands, no checks, auto, or a review setting")
	}
	return nil
}

func hasVerify(c Command) bool {
	return len(c.Checks) > 0 || c.NoChecks || c.Review != "" || hasReviewer(c) || c.ReviewRounds > 0 || c.ReviewRoundsSet
}

func hasReviewer(c Command) bool {
	return c.ReviewHarness != "" || c.ReviewModel != "" || c.ReviewReasoningEffort != "" ||
		c.ReviewHarnessSet || c.ReviewModelSet || c.ReviewReasoningEffortSet || c.ReviewModelsSet || len(c.ReviewModels) > 0
}

// oldLeader refuses c when the live supervisor is too old to honour it.
func oldLeader(s *store.Store, c Command) error {
	l, err := store.CurrentLeader(s.DB)
	if err != nil || !proc.Alive(l.PID, l.PIDStart) {
		return nil
	}
	if c.ReviewModelsSet && len(c.ReviewModels) == 0 || c.ReviewRoundsSet && c.ReviewRounds == 0 {
		v, _, err := store.MetaValue(s.DB, store.RotationOverridesMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor can't clear review rotation overrides; ask the user before restarting it with this ak, then try again")
		}
	}
	if c.ReviewHarnessSet && c.ReviewHarness == "" || c.ReviewModelSet && c.ReviewModel == "" ||
		c.ReviewReasoningEffortSet && c.ReviewReasoningEffort == "" {
		v, _, err := store.MetaValue(s.DB, store.ReviewOverridesMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which can't clear reviewer "+
				"overrides, ask the user before restarting it with this ak, then try again", l.PID)
		}
	}
	if c.Skill != "" {
		v, _, err := store.MetaValue(s.DB, store.ReportSkillMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which ignores a report's "+
				"skill; ask the user before restarting it with this ak, then try again", l.PID)
		}
	}
	rotation := len(c.ReviewModels) > 0 || c.ReviewRounds > 0
	if c.Kind == lane.KindDev && c.Repo != "" {
		d, err := submissionDefaults(s.DB)
		if err != nil {
			return err
		}
		root, err := devlane.RepoRoot(c.Repo)
		if err != nil {
			root = c.Repo // the submit event reports an invalid checkout
		}
		rc, err := devlane.LoadRepoConfig(s.DB, root)
		if err != nil {
			return err
		}
		rotation = rotation || len(rc.ReviewModels) > 0 || rc.ReviewRounds > 0 ||
			d.Env["AK_REVIEW_MODELS"] != "" || d.Env["AK_REVIEW_ROUNDS"] != ""
	}
	if rotation {
		v, _, err := store.MetaValue(s.DB, store.RotationMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor ignores review rotation; ask the user before restarting it with this ak, then try again")
		}
	}
	if c.Repo != "" {
		d, err := submissionDefaults(s.DB)
		if err != nil {
			return err
		}
		if d, err = d.inWorkspace(s.DB, c.WorkspaceID); err != nil {
			return err
		}
		rc, err := devlane.LoadRepoConfig(s.DB, c.Repo)
		if err != nil {
			return err
		}
		d.resolveLaunch(&c, rc)
		c.ReviewHarness = firstOf(c.ReviewHarness, firstOf(rc.ReviewHarness,
			firstOf(d.WS.ReviewHarness, d.Env["AK_REVIEW_HARNESS"])))
		rh, rm, _ := d.resolveReview(c.ReviewHarness, c.ReviewModel, rc, c.Harness)
		c.ReviewModel = rm
		c.ReviewReasoningEffort, _ = d.resolveReviewEffort(c.ReviewReasoningEffort, rc, rh)
	}
	if c.ReasoningEffort != "" || c.ReviewReasoningEffort != "" {
		v, _, err := store.MetaValue(s.DB, store.EffortMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which ignores reasoning effort, "+
				"ask the user before restarting it with this ak, then try again", l.PID)
		}
	}
	if c.Model != "" || c.ReviewHarness != "" || c.ReviewModel != "" {
		v, _, err := store.MetaValue(s.DB, store.ModelsMeta)
		if err != nil {
			return err
		}
		if v != fmt.Sprint(l.Epoch) {
			return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which ignores lane models and "+
				"review harness settings, ask the user before restarting it with this ak, then try again", l.PID)
		}
	}
	switch {
	case !l.Kinds && (c.Kind != lane.KindDev || c.Delivery != devlane.DeliverPR):
		return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which may run this "+
			"as a dev lane and open a PR; ask the user before restarting it with this ak, then try again", l.PID)
	case !l.Verify && hasVerify(c):
		return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which ignores check and review settings; ask the user before restarting it with this ak, then try again", l.PID)
	case !l.Follow && c.Follow == devlane.FollowOn:
		return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which can't follow a PR; "+
			"ask the user before restarting it with this ak, then try again", l.PID)
	case !l.Workspaces && c.WorkspaceID != 0:
		return oldWorkspaceLeader(l)
	}
	return nil
}

var harnessRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// leaderHarness refuses a harness the running supervisor cannot launch; with
// none running, the next one refuses the launch instead.
func leaderHarness(s *store.Store, name string) error {
	l, err := store.CurrentLeader(s.DB)
	if err != nil || !proc.Alive(l.PID, l.PIDStart) {
		return nil
	}
	names, known, err := store.LeaderHarnesses(s.DB)
	if err != nil {
		return err
	}
	if !known {
		return fmt.Errorf("the running supervisor (pid %d) was started by an older ak, which runs every lane on its "+
			"default harness; ask the user before restarting it with this ak, then try again", l.PID)
	}
	if !slices.Contains(names, name) {
		return fmt.Errorf("the running supervisor (pid %d) has no harness %s (it has %s)", l.PID, name,
			strings.Join(names, ", "))
	}
	return nil
}

// OldVerifyLeader says why the live supervisor in home, if any, would ignore
// check and review settings, or "".
func OldVerifyLeader(home string) string {
	if _, err := os.Stat(DBPath(home)); err != nil {
		return ""
	}
	s, err := store.Open(DBPath(home))
	if err != nil {
		return ""
	}
	defer s.Close()
	if err := oldLeader(s, Command{Kind: lane.KindDev, Delivery: devlane.DeliverPR, NoChecks: true}); err != nil {
		return err.Error()
	}
	return ""
}

var laneIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ReviewRotationReady refuses settings a live older supervisor would ignore.
func ReviewRotationReady(s *store.Store) error {
	return oldLeader(s, Command{Kind: lane.KindDev, Delivery: devlane.DeliverPR, ReviewRounds: 1})
}

// Submit queues a new lane, using gh for repo identity checks.
// It returns the lane id and the event id.
func Submit(s *store.Store, now int64, gh string, c Command) (string, int64, error) {
	return SubmitRecord(s, now, gh, c, nil)
}

// SubmitRecord is Submit with record run in the transaction that queues the
// lane, so what record writes lands if and only if the submit does. An error
// from record refuses the submit.
func SubmitRecord(s *store.Store, now int64, gh string, c Command, record func(q store.Q, laneID string) error) (string, int64, error) {
	id, ev, _, err := submit(s, now, gh, c, "", record)
	return id, ev, err
}

// SubmitDash queues a new lane from the dashboard, with source dash and the
// dedup key dash:submit::<nonce>. nonce is the page's, one per submit and
// reused on a retry, so a double click or a resent POST finds the event
// already there: inserted is false, and the lane and event are that
// submit's.
func SubmitDash(s *store.Store, now int64, gh, nonce string, c Command) (laneID string, ev int64, inserted bool, err error) {
	if len(nonce) < 16 || len(nonce) > 64 {
		return "", 0, false, errors.New("a submit needs a nonce of 16 to 64 characters")
	}
	return submit(s, now, gh, c, nonce, nil)
}

// laneTaken says whether a lane, or a submit from chat, has id already.
func laneTaken(q store.Q, id string) (bool, error) {
	var n int
	err := q.QueryRow(`SELECT (SELECT COUNT(*) FROM lanes WHERE id = ?) + (SELECT COUNT(*) FROM events WHERE dedup_key = ?)`,
		id, "submit:"+id).Scan(&n)
	return n > 0, err
}

// PrepareSubmit runs submit's checks on c and returns it as the submit
// event carries it: kind and delivery filled in, the repo made absolute and
// its aliases refreshed, and the title defaulted. Defaults stay unresolved,
// so the supervisor resolves them when it takes the event.
func PrepareSubmit(s *store.Store, gh string, c Command) (Command, error) {
	c.Task = strings.TrimSpace(c.Task)
	if c.Task == "" {
		return c, errors.New("empty task")
	}
	// The task goes into the brief, the run logs and the lane's history.
	if memory.HasSecret(c.Task) || memory.HasSecret(c.Title) {
		return c, errors.New("not submitted: the task looks like it holds a secret (a token or private key), " +
			"and the kernel keeps task text in briefs, logs and history; name where the secret lives instead, " +
			"such as an environment variable")
	}
	if err := ApplyRegistry(s.DB, &c); err != nil {
		return c, err
	}
	if err := ResolveWorkspace(s.DB, &c); err != nil {
		return c, err
	}
	defaults, err := submissionDefaults(s.DB)
	if err != nil {
		return c, err
	}
	resolved := c
	reviewers, err := defaults.resolveCommand(s.DB, &resolved)
	if err != nil {
		return c, err
	}
	if c.Kind, c.Delivery, err = KindDelivery(c.Kind, c.Delivery); err != nil {
		return c, err
	}
	if c.Base != "" && !devlane.ValidBranch(c.Base) {
		return c, fmt.Errorf("bad base branch %q", c.Base)
	}
	if err := submitFollow(c, c.Kind, c.Delivery); err != nil {
		return c, err
	}
	if err := submitChecks(&c, c.Kind); err != nil {
		return c, err
	}
	if err := submitSkill(&c, c.Kind); err != nil {
		return c, err
	}
	if err := oldLeader(s, c); err != nil {
		return c, fmt.Errorf("not submitted: %w", err)
	}
	if c.Harness = strings.TrimSpace(c.Harness); c.Harness != "" {
		if !harnessRe.MatchString(c.Harness) {
			return c, fmt.Errorf("bad harness %q", c.Harness)
		}
		if err := leaderHarness(s, c.Harness); err != nil {
			return c, fmt.Errorf("not submitted: %w", err)
		}
	}
	for _, reviewer := range reviewers {
		if err := leaderHarness(s, reviewer.Harness); err != nil {
			return c, fmt.Errorf("review not configured: %w", err)
		}
	}
	repo, err := filepath.Abs(c.Repo)
	if err != nil {
		return c, err
	}
	c.Repo = repo
	if err := refreshRepoAliases(s, gh, repo); err != nil {
		return c, err
	}
	if c.Title == "" {
		c.Title = defaultTitle(c.Task)
	}
	return c, nil
}

// submit is SubmitRecord, and SubmitDash when nonce is set.
func submit(s *store.Store, now int64, gh string, c Command, nonce string, record func(q store.Q, laneID string) error) (string, int64, bool, error) {
	c, err := PrepareSubmit(s, gh, c)
	if err != nil {
		return "", 0, false, err
	}
	// A taken id would return the earlier submit's event as this one's. A
	// page submit's key is its nonce, so it looks for a taken id itself.
	for range 5 {
		id := newLaneID()
		ne := store.NewEvent{Source: "captain", Type: "captain." + CmdSubmit, LaneID: id, DedupKey: "submit:" + id, Payload: c}
		if nonce != "" {
			ne.Source, ne.DedupKey = SourceDash, DashDedupKey(CmdSubmit, "", nonce)
		}
		var ev int64
		var inserted, taken bool
		err := s.Tx(func(tx *sql.Tx) error {
			var err error
			if nonce != "" {
				if taken, err = laneTaken(tx, id); err != nil || taken {
					return err
				}
			}
			ev, inserted, err = store.InsertEvent(tx, now, ne)
			switch {
			case err == nil && !inserted && nonce != "":
				// The page sent this submit already: it's that one's lane.
				e, err := store.GetEvent(tx, ev)
				if err == nil {
					id = e.LaneID
				}
				return err
			case err != nil || !inserted || record == nil:
				return err
			}
			return record(tx, id)
		})
		switch {
		case err != nil:
			return "", 0, false, err
		case inserted || nonce != "" && !taken:
			return id, ev, inserted, nil
		}
	}
	return "", 0, false, errors.New("not submitted: no free lane id")
}

func submitChecks(c *Command, kind string) error {
	if err := VerifyOptions(c, false); err != nil {
		return err
	}
	if kind == lane.KindReport && hasVerify(*c) {
		return errors.New("a report lane delivers nothing, so it runs no checks or review; drop those settings")
	}
	switch {
	case c.PR < 0:
		return fmt.Errorf("bad PR number %d", c.PR)
	case c.PR > 0 && kind != lane.KindReport:
		return errors.New("only a report lane reviews a PR; submit it with kind report")
	}
	return nil
}

// submitFollow checks a submit's follow setting: only a PR lane has a PR to
// follow.
func submitFollow(c Command, kind, delivery string) error {
	switch {
	case c.Follow != "" && c.Follow != devlane.FollowOn && c.Follow != devlane.FollowOff:
		return fmt.Errorf("follow is on or off, not %q", c.Follow)
	case c.Follow == devlane.FollowOn && (kind != lane.KindDev || delivery != devlane.DeliverPR):
		return errors.New("only a dev lane delivered to a PR has a PR to follow")
	}
	return nil
}

// ParsePR reads a PR given as a number or as its URL, which must be on the
// origin of the repo at dir.
func ParsePR(s, dir string) (int, error) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "#"))
	if s == "" {
		return 0, nil
	}
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 {
			return 0, fmt.Errorf("bad PR number %d", n)
		}
		return n, nil
	}
	host, repo, n, err := devlane.ParsePRURL(s)
	if err != nil {
		return 0, errors.New("pr: give a PR number or its URL")
	}
	key, err := memory.RepoKey(dir)
	if err != nil {
		return 0, err
	}
	if !strings.EqualFold(key, host+"/"+repo) {
		return 0, fmt.Errorf("PR %s is not on the repo's origin (%s); pass the checkout of %s/%s", s, key, host, repo)
	}
	return n, nil
}

var newLaneID = func() string { return "l" + randHex(3) }

// CheckCommand refuses a command whose text can't be sent: empty, or one
// that looks like it holds a secret. The CLI, chat and the dashboard share
// it, so a command queued with no supervisor running is not reported as
// accepted.
func CheckCommand(kind string, c Command) error {
	switch {
	case kind == CmdSteer && strings.TrimSpace(c.Text) == "":
		return errors.New("empty message")
	case kind == CmdAnswer && strings.TrimSpace(c.Answer) == "":
		return errors.New("empty answer")
	case kind == CmdResendNote && c.Note <= 0:
		return errors.New("resend_note needs a note id")
	case kind == CmdFollow && c.Text != "" && strings.TrimSpace(c.Text) == "":
		return errors.New("empty note")
	case kind == CmdFollow && c.Text != "" && c.Follow == devlane.FollowOff:
		return errors.New("a note goes only with starting to follow, which sends the lane back with it")
	case (kind == CmdSteer || kind == CmdFollow) && memory.HasSecret(c.Text), kind == CmdAnswer && memory.HasSecret(c.Answer):
		return errors.New("not sent: the text looks like it holds a secret (a token or private key), " +
			"and the kernel keeps it in briefs, logs and history; name where the secret lives instead, " +
			"such as an environment variable")
	}
	return nil
}

// Send queues a captain command for an existing lane.
func Send(s *store.Store, now int64, kind, laneID string, c Command) (int64, error) {
	id, _, err := send(s, now, "captain", fmt.Sprintf("captain:%s:%s:%s", kind, laneID, randHex(8)), kind, laneID, c)
	return id, err
}

// SendDash queues a command from the dashboard, with source dash. nonce is
// the page's, one per action and reused on a retry, so a double click or a
// resent POST finds the event already there: inserted is false and id is
// that event. Every lane command carries AtMove, and an answer its Decision.
func SendDash(s *store.Store, now int64, kind, laneID, nonce string, c Command) (id int64, inserted bool, err error) {
	switch {
	case !slices.Contains(DashKinds, kind):
		return 0, false, fmt.Errorf("the dashboard doesn't send %s", kind)
	case len(nonce) < 16 || len(nonce) > 64:
		return 0, false, errors.New("an action needs a nonce of 16 to 64 characters")
	case kind == CmdRedrive && c.Event == 0:
		return 0, false, errors.New("redrive needs an event")
	case kind == CmdMarkSent && (c.Event == 0 || c.Effect == 0):
		return 0, false, errors.New("mark_sent needs an effect and its dead event")
	case kind != CmdRedrive && kind != CmdMarkSent && (laneID == "" || c.AtMove == 0):
		return 0, false, errors.New("a lane command needs its lane and the move the page saw")
	case kind == CmdAnswer && c.Decision == 0:
		return 0, false, errors.New("an answer needs the question it answers")
	}
	c.Session, c.Mandate, c.Reason = "", "", ""
	return send(s, now, SourceDash, DashDedupKey(kind, laneID, nonce), kind, laneID, c)
}

// DashDedupKey is the dedup key of a dashboard command: one per kind, lane
// and nonce. A redrive's or mark_sent's lane is "".
func DashDedupKey(kind, laneID, nonce string) string {
	return fmt.Sprintf("dash:%s:%s:%s", kind, laneID, nonce)
}

func send(s *store.Store, now int64, source, dedup, kind, laneID string, c Command) (int64, bool, error) {
	if err := CheckCommand(kind, c); err != nil {
		return 0, false, err
	}
	switch {
	case kind == CmdSetChecks:
		if err := VerifyOptions(&c, true); err != nil {
			return 0, false, err
		}
		if err := oldLeader(s, Command{Kind: lane.KindDev, Delivery: devlane.DeliverPR, NoChecks: true,
			ReviewHarness: c.ReviewHarness, ReviewModel: c.ReviewModel, ReviewReasoningEffort: c.ReviewReasoningEffort,
			ReviewHarnessSet: c.ReviewHarnessSet, ReviewModelSet: c.ReviewModelSet,
			ReviewReasoningEffortSet: c.ReviewReasoningEffortSet,
			ReviewModels:             c.ReviewModels, ReviewRounds: c.ReviewRounds,
			ReviewModelsSet: c.ReviewModelsSet, ReviewRoundsSet: c.ReviewRoundsSet}); err != nil {
			return 0, false, fmt.Errorf("not sent: %w", err)
		}
	case kind == CmdFollow && c.Follow != devlane.FollowOff:
		if err := oldLeader(s, Command{Kind: lane.KindDev, Delivery: devlane.DeliverPR, Follow: devlane.FollowOn}); err != nil {
			return 0, false, fmt.Errorf("not sent: %w", err)
		}
	}
	var id int64
	var inserted bool
	err := s.Tx(func(tx *sql.Tx) error {
		ws, err := commandWorkspace(tx, laneID, c)
		if err != nil {
			return err
		}
		p, err := store.GetPresence(tx, ws)
		if err != nil {
			return err
		}
		if p.Mode != store.Away && (c.Mandate != "" || c.Reason != "") {
			return errors.New("mandate and reason are for away mode only; nothing was sent")
		}
		audited := kind == CmdAnswer || kind == CmdRetry || kind == CmdSteer || kind == CmdRedrive || kind == CmdCleanup ||
			kind == CmdPostReview || kind == CmdResendNote
		if c.Mandate != "" && !audited {
			return errors.New("mandate is supported only for answer, retry, steer, redrive, cleanup, post_review and resend_note")
		}
		// A review goes out under the user's name, so while away the
		// captain needs the mandate sentence that covers it. The user's own
		// CLI command needs none.
		if kind == CmdPostReview && p.Mode == store.Away && c.Session != "" && strings.TrimSpace(c.Mandate) == "" {
			return errors.New("while away, post_review needs the mandate sentence that covers posting this review; nothing was sent")
		}
		if kind == CmdResendNote {
			// The supervisor checks again when it takes the command, which
			// also covers a redrive of a dead one.
			if r, err := store.GetNote(tx, c.Note); err == nil {
				if err := unknownWhileAway(&r, p); err != nil {
					return err
				}
			}
		}
		if c.Reason != "" && kind != CmdAnswer {
			return errors.New("reason is supported only for answer; nothing was sent")
		}
		// An answer under the decide preset that the user's own words don't
		// cover is a judgement call: it records the question and a reason.
		var question string
		if kind == CmdAnswer && p.Mode == store.Away && (c.Reason != "" ||
			p.Preset == store.PresetDecide && c.Mandate != "" && !strings.Contains(p.Instructions, c.Mandate)) {
			if question, err = openQuestion(tx, laneID, c.Decision); err != nil {
				return err
			}
		}
		id, inserted, err = store.InsertEvent(tx, now, store.NewEvent{Source: source, Type: "captain." + kind,
			LaneID: laneID, DedupKey: dedup, Payload: c})
		if err != nil || !inserted {
			return err
		}
		if p.Mode == store.Away && audited && (c.Session != "" || c.Mandate != "") {
			action := kind
			switch kind {
			case CmdAnswer:
				action += ": " + c.Answer
			case CmdSteer:
				action += ": " + c.Text
			case CmdRedrive:
				action += fmt.Sprintf(" event %d", c.Event)
			case CmdResendNote:
				action += fmt.Sprintf(" note %d", c.Note)
			}
			return store.RecordAwayAction(tx, now, store.AwayAction{Workspace: ws, Kind: kind, Action: action, Mandate: c.Mandate,
				LaneID: laneID, EventID: id, Session: c.Session, Question: question, Reason: c.Reason})
		}
		return nil
	})
	return id, inserted, err
}

// commandWorkspace is the workspace whose away mandate covers a command on
// laneID: the lane's, a redriven event's lane's, a resent note's, else the
// sending session's.
func commandWorkspace(q store.Q, laneID string, c Command) (int64, error) {
	if laneID == "" && c.Note != 0 {
		r, err := store.GetNote(q, c.Note)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, err
		}
		if err == nil && r.WorkspaceID != 0 {
			return r.WorkspaceID, nil
		}
		laneID = r.LaneID
	}
	if laneID == "" && c.Event != 0 {
		e, err := store.GetEvent(q, c.Event)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, err
		}
		if e != nil {
			laneID = e.LaneID
		}
	}
	if laneID == "" {
		return c.SessionWorkspace, nil
	}
	l, err := store.GetLane(q, laneID)
	if errors.Is(err, store.ErrNotFound) {
		return c.SessionWorkspace, nil
	}
	if err != nil {
		return 0, err
	}
	return l.WorkspaceID, nil
}

// openQuestion is the text of the question an answer is for: the decision
// id when given, else the lane's open question.
func openQuestion(q store.Q, laneID string, id int64) (string, error) {
	ds, err := store.Decisions(q, laneID, true)
	if err != nil {
		return "", err
	}
	for _, d := range ds {
		if id == 0 || d.ID == id {
			return d.Question, nil
		}
	}
	return "", errors.New("the lane has no such open question; nothing was sent")
}

// HasWorktree reports whether l has a worktree. git can make one and still
// fail (a post-checkout hook, say), and a launch can die before recording it,
// so the directory counts too.
func HasWorktree(l *store.Lane) bool {
	if l.WorktreeState == "present" {
		return true
	}
	_, err := os.Stat(l.Worktree)
	return l.WorktreeState == "none" && l.Worktree != "" && err == nil
}

// KindDelivery checks a lane kind and its delivery mode. A report lane
// delivers nothing, so it takes no delivery.
func KindDelivery(kind, delivery string) (string, string, error) {
	kind, err := lane.ParseKind(kind)
	if err != nil {
		return "", "", err
	}
	if kind == lane.KindReport {
		if delivery != "" && delivery != devlane.DeliverNone {
			return "", "", fmt.Errorf("a report lane delivers nothing; drop delivery %q", delivery)
		}
		return kind, devlane.DeliverNone, nil
	}
	delivery, err = devlane.ParseDelivery(delivery)
	return kind, delivery, err
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// judgeAnsweredFirst says, when the captain answers l after the judge already
// answered its latest question, what the judge answered. The answer is the
// worker's own option, so it's quoted.
func (sv *Supervisor) judgeAnsweredFirst(l *store.Lane) (string, error) {
	open, err := store.Decisions(sv.S.DB, l.ID, true)
	if err != nil || len(open) > 0 {
		return "", err
	}
	d, err := store.LastJudgeAnswer(sv.S.DB, l.ID)
	if err != nil || d == nil {
		return "", err
	}
	return fmt.Sprintf("the kernel's judge already answered lane %s's question %d (verdict %d), so your answer "+
		"wasn't sent. The question was %s, and the judge answered %s. To change course, steer the lane", l.ID, d.ID,
		d.VerdictID, quoteWords(d.Question), quoteWords(d.Answer)), nil
}

func (sv *Supervisor) handleCaptain(ev *store.Event) (outcome, error) {
	var c Command
	if err := json.Unmarshal(ev.Payload, &c); err != nil {
		return outcome{}, reject("bad payload: %v", err)
	}
	kind := strings.TrimPrefix(ev.Type, "captain.")
	switch kind {
	case CmdAdopt:
		return sv.adopt(ev, c)
	case CmdSubmit:
		return sv.submit(ev, c)
	case CmdMarkSent:
		return sv.markSent(ev, c)
	case CmdResendNote:
		return sv.resendNote(ev, c)
	case CmdRedrive:
		dead, err := store.GetEvent(sv.S.DB, c.Event)
		if err != nil || dead.Status != "dead" {
			return outcome{}, reject("event %d is not dead", c.Event)
		}
		return outcome{fmt.Sprintf("event %d requeued", c.Event), func(tx *sql.Tx) error {
			if err := store.Redrive(tx, c.Event, sv.now()); err != nil || dead.LaneID == "" {
				return err
			}
			return sv.auditLane(tx, dead.LaneID, dead.RunID, ev.ID, "event_redrive", fmt.Sprintf("event %d %s requeued", dead.ID, dead.Type))
		}}, nil
	}

	l, err := store.GetLane(sv.S.DB, ev.LaneID)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{}, reject("no lane %q", ev.LaneID)
	}
	if err != nil {
		return outcome{}, err
	}
	if l.ReviewOf != "" {
		return outcome{}, reject("lane %s is the kernel's review of lane %s and closes when it is over; "+
			"to stop it, turn lane %s's review off or cancel that lane", l.ID, l.ReviewOf, l.ReviewOf)
	}
	if l.JudgeOf != "" {
		return outcome{}, reject("lane %s is the kernel's judge for lane %s and closes when it is over, "+
			"at its deadline at the latest", l.ID, l.JudgeOf)
	}
	// A review-only lane has no worker to send back, so nothing could push.
	if devlane.ReviewOnly(l) && (kind == CmdSteer || kind == CmdRetry || kind == CmdResume || kind == CmdAnswer) {
		return outcome{}, reject("lane %s is review-only and runs no worker. Adopt the PR without -review to fix it", l.ID)
	}
	// A post_review whose post has started passed guard then, and the review
	// may be on the PR now, so its result is recorded however the lane moved.
	if kind == CmdPostReview && sv.deliveries[ev.ID] != nil {
		return sv.postReview(ev, l)
	}
	if err := sv.guard(l, kind, c); err != nil {
		return outcome{}, err
	}
	if l.State == string(lane.Parked) && l.ReviewCycle.Pending && (kind == CmdResume || kind == CmdSteer) {
		return outcome{}, reject("answer the review limit question: ship anyway, give it N more rounds, or fail")
	}
	if l.State == string(lane.Parked) && l.SizeGate.Pending && (kind == CmdResume || kind == CmdSteer) {
		return outcome{}, reject("answer the diff size question: %s", strings.Join(sizeOptions(l), " or "))
	}
	if l.State == string(lane.Parked) && l.ChecksGate.Pending && (kind == CmdResume || kind == CmdSteer) {
		return outcome{}, reject("%s", checksQuestion(l))
	}
	if l.State == string(lane.Parked) && l.ReviewCycle.RefusedHead != "" && (kind == CmdResume || kind == CmdSteer) {
		return outcome{}, reject("answer the reviewer question: %s or fail", ReviewerAgain)
	}
	switch kind {
	case CmdApproveReplies:
		return sv.approveReplies(l, c.ReplyIDs)
	case CmdPostReview:
		return sv.postReview(ev, l)
	case CmdSteer:
		return sv.steer(ev, l, c.Text)
	case CmdSetChecks:
		return sv.setChecks(ev, l, c)
	case CmdFollow:
		if c.Text != "" && c.Follow == devlane.FollowOff {
			return outcome{}, reject("a note goes only with starting to follow")
		}
		return sv.follow(ev, l, c.Follow != devlane.FollowOff, c.Text)
	case CmdResume:
		if l.State == string(lane.Parked) && l.ParkedReason == lane.ReasonFollow {
			return sv.follow(ev, l, true, "")
		}
	}
	if kind == CmdAnswer {
		if l.State == string(lane.Parked) && l.ReviewCycle.Pending {
			return sv.answerReviewLimit(ev, l, c.Answer)
		}
		if l.State == string(lane.Parked) && l.SizeGate.Pending {
			return sv.answerSizeGate(ev, l, c.Answer)
		}
		if l.State == string(lane.Parked) && l.ChecksGate.Pending && l.ChecksGate.Base != "" {
			return sv.answerBaseRed(ev, l, c.Answer)
		}
		if l.State == string(lane.Parked) && l.ChecksGate.Pending {
			return sv.answerChecksGate(ev, l, c.Answer)
		}
		if l.State == string(lane.Parked) && l.ReviewCycle.RefusedHead != "" {
			return sv.answerReviewerGate(ev, l, c.Answer)
		}
		if why, err := sv.judgeAnsweredFirst(l); err != nil || why != "" {
			if err != nil {
				return outcome{}, err
			}
			return outcome{}, reject("%s", why)
		}
	}
	// Check the transition before any side effect.
	le := lane.Event(kind)
	if _, err := lane.Next(lane.State(l.State), le, lane.Captain); err != nil {
		if (kind == CmdDiscard || kind == CmdCleanup) && (l.State == string(lane.Running) || l.State == string(lane.Verifying)) {
			return outcome{}, reject("lane %s is %s; cancel it first", l.ID, l.State)
		}
		return outcome{}, reject("%v", err)
	}
	move := func(detail string, before func(tx *sql.Tx) error) func(tx *sql.Tx) error {
		return func(tx *sql.Tx) error {
			if before != nil {
				if err := before(tx); err != nil {
					return err
				}
			}
			return sv.move(tx, l, le, lane.Captain, ev.ID, l.CurrentRunID, detail)
		}
	}

	switch kind {
	case CmdAnswer:
		open, err := store.Decisions(sv.S.DB, l.ID, true)
		if err != nil {
			return outcome{}, err
		}
		if len(open) == 0 {
			return outcome{}, reject("lane %s has no open question", l.ID)
		}
		if strings.TrimSpace(c.Answer) == "" {
			return outcome{}, reject("empty answer")
		}
		return outcome{"answered; lane requeued", move(c.Answer, func(tx *sql.Tx) error {
			l.Relaunches, l.NotBefore, l.OutcomeReason = 0, 0, ""
			return sv.closeQuestions(tx, l, c.Answer)
		})}, nil

	case CmdResume:
		return outcome{"lane requeued", move("", func(tx *sql.Tx) error {
			l.Relaunches, l.NotBefore, l.OutcomeReason = 0, 0, ""
			return sv.closeQuestions(tx, l, "") // an unanswered question is withdrawn
		})}, nil

	case CmdPause, CmdCancel:
		stopped, err := sv.appOf(l).Stop(sv.runCtx(), l, lane.Event(kind), ev.ID)
		if err != nil {
			return outcome{}, err
		}
		r, err := sv.exitCurrent(l)
		if err != nil {
			return outcome{}, err
		}
		result := "paused; worktree kept"
		switch {
		case kind == CmdCancel && !HasWorktree(l):
			result = "cancelled before it made a worktree"
		case kind == CmdCancel:
			result = "cancelled; worktree kept at " + l.Worktree
		}
		detail := stopped.Note
		if detail != "" {
			result += "; " + detail
		}
		return outcome{result, move(detail, func(tx *sql.Tx) error {
			if stopped.Change != nil {
				if err := stopped.Change(tx); err != nil {
					return err
				}
			}
			if r != nil {
				if err := sv.endRun(tx, r, kind+" by captain"); err != nil {
					return err
				}
			}
			if kind == CmdCancel {
				if err := sv.closeQuestions(tx, l, ""); err != nil {
					return err
				}
				return sv.retirePRReplies(tx, l)
			}
			return nil
		})}, nil

	case CmdRetry:
		return outcome{"lane requeued", move("", func(*sql.Tx) error {
			l.Relaunches, l.VerifyAttempts, l.NotBefore, l.Feedback, l.OutcomeReason = 0, 0, 0, "", ""
			l.VerifyStep = ""
			return nil
		})}, nil

	case CmdCleanup:
		result, err := sv.appOf(l).Release(sv.runCtx(), l, false, ev.ID)
		if err != nil {
			return outcome{}, err
		}
		return outcome{result, move("", func(tx *sql.Tx) error {
			l.WorktreeState = "removed"
			l.FollowRound, l.FollowBrief = "", ""
			return sv.retirePRReplies(tx, l)
		})}, nil

	case CmdDiscard:
		// A parked lane's run has normally exited already; make sure.
		r, err := sv.exitCurrent(l)
		if err != nil {
			return outcome{}, err
		}
		result, err := sv.appOf(l).Release(sv.runCtx(), l, true, ev.ID)
		if err != nil {
			return outcome{}, err
		}
		return outcome{result, move("", func(tx *sql.Tx) error {
			if r != nil {
				if err := sv.endRun(tx, r, "discard by captain"); err != nil {
					return err
				}
			}
			l.WorktreeState = "removed"
			l.FollowRound, l.FollowBrief = "", ""
			if err := sv.closeQuestions(tx, l, ""); err != nil {
				return err
			}
			return sv.retirePRReplies(tx, l)
		})}, nil
	}
	return outcome{}, reject("unknown command %q", kind)
}

// steer stores a captain message for the lane's worker. A running worker is
// rung to read it (see ring), a verifying lane stops verifying to run its
// worker again (see steerVerifying), and any other lane gets it in its next
// run's prompt.
func (sv *Supervisor) steer(ev *store.Event, l *store.Lane, text string) (outcome, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return outcome{}, reject("empty message")
	}
	if l.State == string(lane.Done) || l.State == string(lane.Closed) {
		return outcome{}, reject("lane %s is %s; no worker will run on it again", l.ID, l.State)
	}
	m := &store.Message{LaneID: l.ID, Text: text, CreatedAt: sv.now()}
	if followed(l) {
		// A message to a followed lane is a round of its own, outside the
		// round limit, on whatever the PR shows.
		return outcome{"message queued; the worker resumes on the PR with it", func(tx *sql.Tx) error {
			return sv.steerRound(tx, l, ev, text)
		}}, nil
	}
	result := "message queued; the worker gets it when the lane next runs"
	switch lane.State(l.State) {
	case lane.Running:
		result = "message queued; the running worker is told to read it"
		if r, err := store.GetRun(sv.S.DB, l.CurrentRunID); err == nil && stuckLaunch(r) {
			result = "message queued; the lane's launch failed, so the next run gets it in its prompt"
		}
	}
	queue := func(tx *sql.Tx) error {
		if err := store.InsertMessage(tx, m); err != nil {
			return err
		}
		return sv.audit(tx, l, l.CurrentRunID, ev.ID, "steer", fmt.Sprintf("message %d: %s", m.Seq, text))
	}
	if l.State == string(lane.Verifying) {
		return sv.steerVerifying(ev, l, queue)
	}
	return outcome{result, queue}, nil
}

// steerVerifying stops verifying lane l and requeues its worker with the
// message queue stores: checks or a review of a head the worker is about to
// change are wasted, and a lane that delivered would never read it. A
// delivery that has begun pushing can't be taken back, so it goes ahead.
// Then the message waits for the steer round the lane starts once it follows
// its PR (see missedSteers), and a lane that won't follow one refuses it,
// since no worker would read it.
func (sv *Supervisor) steerVerifying(ev *store.Event, l *store.Lane, queue func(*sql.Tx) error) (outcome, error) {
	if !sv.takeBackDelivery(l.ID) {
		if sv.followsAfterDelivery(l) {
			return outcome{"message queued; the lane had already begun delivering its head, so verification goes on, " +
				"and the worker gets the message in a steer round once the lane follows its PR", queue}, nil
		}
		hint := ""
		if l.Delivery == "" || l.Delivery == devlane.DeliverPR {
			hint = ", or follow the lane's PR with it as the note"
		}
		return outcome{}, reject("lane %s has already begun delivering its head, which can't be taken back, and it won't follow "+
			"a PR after, so no worker would read the message; it isn't queued. Once the lane is done, send it in a new task%s", l.ID, hint)
	}
	stopped, err := sv.appOf(l).Stop(sv.runCtx(), l, lane.Event(CmdSteer), ev.ID)
	if err != nil {
		return outcome{}, err
	}
	return outcome{"message queued; verification stopped and the worker is requeued to read it", func(tx *sql.Tx) error {
		if stopped.Change != nil {
			if err := stopped.Change(tx); err != nil {
				return err
			}
		}
		if err := queue(tx); err != nil {
			return err
		}
		// A steer isn't a failed attempt: nothing counts against the
		// verify limit, and the prompt carries the message, not feedback.
		l.VerifyStep, l.Feedback = "", ""
		return sv.move(tx, l, lane.VerifyReject, lane.Kernel, ev.ID, l.CurrentRunID, "captain steered: verification stopped")
	}}, nil
}

// followsAfterDelivery reports whether verifying lane l follows its PR once
// the delivery under way ends: as follows, with the PR that delivery opens
// for a lane that has none yet.
func (sv *Supervisor) followsAfterDelivery(l *store.Lane) bool {
	c := *l
	if c.PRURL == "" && (c.Delivery == "" || c.Delivery == devlane.DeliverPR) {
		c.PRURL = "pending"
	}
	return sv.follows(&c)
}

// resumeNotFound has the poller read lane l's PR again, with a fresh count,
// when it stopped reading it as not found. ok is false when follow's usual
// path takes the command: no such stop, a note to send back, or a done lane
// or one parked on its PR on a forge that follows PRs, which that path starts
// following and reads again.
func (sv *Supervisor) resumeNotFound(ev *store.Event, l *store.Lane, note string) (outcome, bool, error) {
	_, follows := sv.cfg.Forge.(devlane.PRFollower)
	usual := l.State == string(lane.Done) || l.State == string(lane.Parked) && l.ParkedReason == lane.ReasonFollow
	if note != "" || l.PRURL == "" || usual && follows {
		return outcome{}, false, nil
	}
	if stopped, err := sv.readsStopped(l); !stopped || err != nil {
		return outcome{}, false, err
	}
	result := sv.resumeText(l)
	return outcome{result, func(tx *sql.Tx) error {
		if err := store.ReopenForgePR(tx, l.ID); err != nil {
			return err
		}
		return sv.audit(tx, l, 0, ev.ID, AuditPRResumed, result)
	}}, true, nil
}

// readsStopped reports whether the poller stopped reading lane l's PR as
// not found.
func (sv *Supervisor) readsStopped(l *store.Lane) (bool, error) {
	f, err := store.GetForgePR(sv.S.DB, l.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && notFoundStop(f, l), err
}

// resumeText says what resumeNotFound does for lane l. Its count starts
// again, but the poller reads the PR only for a lane store.ForgeDue picks
// and, unless the lane follows it, only in a repo whose poller is on.
func (sv *Supervisor) resumeText(l *store.Lane) string {
	reads := "the kernel reads " + l.PRURL + " again"
	if watchingFollow(l) {
		return reads
	}
	stops := "the kernel stops counting " + l.PRURL + " as not found"
	on, _ := sv.forgeOn(l)
	switch lane.State(l.State) {
	case lane.Done, lane.Failed:
		if on {
			return reads
		}
		return stops + ", and reads it again once the repo's PR poller is on"
	case lane.Closed:
		if on {
			return reads
		}
		return stops + ", but doesn't read it, since lane " + l.ID + " is closed and its repo's PR poller is off"
	}
	if on {
		return stops + ", and reads it again once lane " + l.ID + " is done or follows its PR"
	}
	return stops + ", and reads it again once lane " + l.ID + " follows its PR, or is done with the repo's PR poller on"
}

// steerRound queues text to followed lane l as a round of its own, outside
// the round limit, on whatever the PR shows.
func (sv *Supervisor) steerRound(tx *sql.Tx, l *store.Lane, ev *store.Event, text string) error {
	m := &store.Message{LaneID: l.ID, Text: text, CreatedAt: sv.now()}
	if err := store.InsertMessage(tx, m); err != nil {
		return err
	}
	if err := sv.audit(tx, l, l.CurrentRunID, ev.ID, "steer", fmt.Sprintf("message %d: %s", m.Seq, text)); err != nil {
		return err
	}
	if l.State == string(lane.Parked) {
		if err := sv.move(tx, l, lane.Follow, lane.Captain, ev.ID, 0, "steered"); err != nil {
			return err
		}
		l.FollowRounds = 0
	}
	return sv.startSteerRound(tx, l, ev.ID, lane.Captain)
}

// startSteerRound sends following lane l back to its worker in a steer
// round, outside the round limit, on whatever the PR shows.
func (sv *Supervisor) startSteerRound(tx *sql.Tx, l *store.Lane, evID int64, by lane.Actor) error {
	l.FollowRound, l.FollowBrief = devlane.RoundSteer, ""
	seen := devlane.DecodeFollowSeen(l.FollowSeen)
	seen.Pending, seen.Outcomes, seen.RoundHead = nil, nil, ""
	l.FollowSeen = seen.Encode()
	l.FollowTotal++
	l.VerifyAttempts, l.Relaunches, l.NotBefore, l.Feedback, l.OutcomeReason = 0, 0, 0, "", ""
	return sv.move(tx, l, lane.FollowUp, by, evID, 0, "steer")
}

// guard rejects a guarded command the lane has moved past: an answer to a
// question that is no longer the lane's open one, or any command for a lane
// that changed state since the page that sent it rendered.
func (sv *Supervisor) guard(l *store.Lane, kind string, c Command) error {
	q := sv.S.DB
	if kind == CmdAnswer && c.Decision != 0 {
		open, err := store.Decisions(q, l.ID, true)
		if err != nil {
			return err
		}
		switch {
		case len(open) == 0:
			// The judge may have answered it, which says more.
			if why, err := sv.judgeAnsweredFirst(l); err != nil || why != "" {
				if err != nil {
					return err
				}
				return reject("%s", why)
			}
			return reject("lane %s's question %d is no longer open, and it asks nothing now", l.ID, c.Decision)
		case !slices.ContainsFunc(open, func(d store.Decision) bool { return d.ID == c.Decision }):
			return reject("lane %s's question %d is no longer open, and it now asks question %d",
				l.ID, c.Decision, open[len(open)-1].ID)
		}
	}
	if c.AtMove == 0 {
		return nil
	}
	at, err := store.LastMove(q, l.ID)
	if err != nil {
		return err
	}
	if at != c.AtMove {
		return reject("lane %s moved since you looked: it is %s now", l.ID, l.State)
	}
	return nil
}

// follow starts or stops following lane l's PR for the captain. Starting
// takes a done lane delivered to a PR, its PR closed (and maybe reopened
// since) or not, or one the kernel stopped acting on, with a fresh round
// limit; for a lane started late, what the PR already says is taken as
// seen, and the next read decides whether a closed PR is open again.
// Stopping leaves the lane done.
//
// A note sends the lane back with it: once following starts, the note goes
// to the worker as a steer round, in the same transaction, so the worker
// runs on it at once rather than on the PR's next finding.
func (sv *Supervisor) follow(ev *store.Event, l *store.Lane, on bool, note string) (outcome, error) {
	note = strings.TrimSpace(note)
	if !on {
		if l.Follow == devlane.FollowOff && !followed(l) {
			return outcome{}, reject("lane %s isn't followed", l.ID)
		}
		if ids, err := memory.Holding(sv.S.DB, l.ID); err != nil {
			return outcome{}, err
		} else if len(ids) > 0 {
			return outcome{}, reject("lane %s moves memory notes %s into the repo's docs, and the kernel archives them "+
				"only when it sees its PR merge, so it keeps following it. Close its PR to hand the notes back", l.ID, noteIDs(ids))
		}
		result := "the kernel won't follow lane " + l.ID + "'s PR"
		return outcome{result, func(tx *sql.Tx) error {
			l.Follow = devlane.FollowOff
			// No read settles or posts a review-only lane's drafts now.
			if err := sv.retireDrafts(tx, l); err != nil {
				return err
			}
			if followed(l) {
				l.OutcomeReason = ""
				return sv.move(tx, l, lane.Unfollow, lane.Captain, ev.ID, 0, "unfollowed")
			}
			if err := store.SaveLane(tx, l, sv.now()); err != nil {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, "unfollow", result)
		}}, nil
	}
	if out, ok, err := sv.resumeNotFound(ev, l, note); ok || err != nil {
		return out, err
	}
	switch {
	case l.Pack != lane.KindDev || l.Delivery != "" && l.Delivery != devlane.DeliverPR:
		return outcome{}, reject("lane %s isn't delivered to a PR, so it has none to follow", l.ID)
	case l.State == string(lane.Following):
		stopped, err := sv.readsStopped(l)
		if err != nil {
			return outcome{}, err
		}
		if stopped {
			return outcome{}, reject("lane %s is following its PR already, but the kernel stopped reading it as not found; "+
				"follow_lane with no note reads it again, then steer the lane", l.ID)
		}
		return outcome{}, reject("lane %s is following its PR already", l.ID)
	case l.State == string(lane.Parked) && l.ParkedReason != lane.ReasonFollow:
		return outcome{}, reject("lane %s is parked (%s), not stopped on its PR; resume it", l.ID, l.ParkedReason)
	case l.State == string(lane.Done) && l.PRURL == "":
		return outcome{}, reject("lane %s has no PR to follow", l.ID)
	case l.State == string(lane.Done) && l.FollowEnd == "merged":
		return outcome{}, reject("lane %s's PR is merged", l.ID)
	case note != "" && l.State == string(lane.Done) && l.FollowEnd == "closed":
		return outcome{}, reject("lane %s's PR is closed, so there's nothing to send back to; "+
			"reopen it and follow the lane, or submit a new lane", l.ID)
	case l.State != string(lane.Done) && l.State != string(lane.Parked):
		switch {
		case note != "" && l.PRURL != "":
			return outcome{}, reject("lane %s is %s on a round for its PR, so it isn't waiting to be sent back; steer it instead",
				l.ID, l.State)
		case note != "":
			return outcome{}, reject("lane %s hasn't delivered its PR yet, so there's nothing to send back; steer it instead", l.ID)
		}
		if l.Follow == devlane.FollowOn {
			return outcome{}, reject("lane %s follows its PR already once it delivers", l.ID)
		}
		return outcome{"the kernel follows lane " + l.ID + "'s PR once it delivers it", func(tx *sql.Tx) error {
			l.Follow = devlane.FollowOn
			if err := store.SaveLane(tx, l, sv.now()); err != nil {
				return err
			}
			return sv.audit(tx, l, 0, ev.ID, "follow", "on, from delivery")
		}}, nil
	}
	if _, ok := sv.cfg.Forge.(devlane.PRFollower); !ok {
		return outcome{}, reject("this supervisor's forge can't follow PRs")
	}
	late := l.State == string(lane.Done)
	result := "the kernel follows " + l.PRURL
	if note != "" {
		result = "sent back with your note; the worker resumes on " + l.PRURL
	}
	return outcome{result, func(tx *sql.Tx) error {
		l.Follow, l.FollowRounds, l.OutcomeReason = devlane.FollowOn, 0, ""
		if late {
			seen := devlane.DecodeFollowSeen(l.FollowSeen)
			seen.Baseline = true
			l.FollowSeen, l.FollowEnd = seen.Encode(), ""
		}
		if err := store.ReopenForgePR(tx, l.ID); err != nil {
			return err
		}
		if err := sv.closeQuestions(tx, l, ""); err != nil {
			return err
		}
		if err := sv.move(tx, l, lane.Follow, lane.Captain, ev.ID, 0, "following "+l.PRURL); err != nil || note == "" {
			return err
		}
		return sv.steerRound(tx, l, ev, note)
	}}, nil
}

func (sv *Supervisor) submit(ev *store.Event, c Command) (outcome, error) {
	if !laneIDRe.MatchString(ev.LaneID) {
		return outcome{}, reject("bad lane id %q", ev.LaneID)
	}
	if _, err := store.GetLane(sv.S.DB, ev.LaneID); err == nil {
		return outcome{}, reject("lane %s exists", ev.LaneID)
	}
	if strings.TrimSpace(c.Task) == "" {
		return outcome{}, reject("empty task")
	}
	// Again here, for a client from before the registry.
	if err := ApplyRegistry(sv.S.DB, &c); err != nil {
		return outcome{}, reject("%v", err)
	}
	kind, delivery, err := KindDelivery(c.Kind, c.Delivery)
	if err != nil {
		return outcome{}, reject("%v", err)
	}
	if err := submitFollow(c, kind, delivery); err != nil {
		return outcome{}, reject("%v", err)
	}
	if len(c.MovesMemory) > 0 && (kind != lane.KindDev || delivery != devlane.DeliverPR) {
		return outcome{}, reject("moves_memory needs a dev lane that delivers a PR: the kernel archives the notes when " +
			"its PR merges")
	}
	if err := submitChecks(&c, kind); err != nil {
		return outcome{}, reject("%v", err)
	}
	if err := submitSkill(&c, kind); err != nil {
		return outcome{}, reject("%v", err)
	}
	if c.Skill != "" {
		if err := CheckReportSkill(sv.S.DB, sv.cfg.Home, c.Skill); err != nil {
			return outcome{}, reject("%v", err)
		}
	}
	if err := ResolveWorkspace(sv.S.DB, &c); err != nil {
		return outcome{}, reject("%v", err)
	}
	if err := laneWorkspace(sv.S.DB, c.WorkspaceID); err != nil {
		return outcome{}, reject("%v", err)
	}
	// Again here too, for a client from before the account check. One that
	// got no answer about the account is tried again, not refused.
	if err := sv.cfg.CheckAccount(sv.S.DB, c); errors.Is(err, devlane.ErrAccountUnchecked) {
		return outcome{}, err
	} else if err != nil {
		return outcome{}, reject("%v", err)
	}
	reviewHarness, reviewModel, reviewEffort := c.ReviewHarness, c.ReviewModel, c.ReviewReasoningEffort
	reviewers, err := sv.defaults.resolveCommand(sv.S.DB, &c)
	if err != nil {
		return outcome{}, reject("%v", err)
	}
	if a, ok := sv.adapterNamed(c.Harness); !ok {
		return outcome{}, reject("harness %s is not configured on this supervisor (have %s)", c.Harness,
			strings.Join(sv.HarnessNames(), ", "))
	} else if why := a.Caps().Refuses(adapter.LaunchSpec{Model: c.Model, ReasoningEffort: c.ReasoningEffort}); why != "" {
		return outcome{}, reject("%s", why)
	} else if c.Skill != "" && !a.Caps().LoadSkills {
		return outcome{}, reject("harness %s can't load a skills pack, so it can't start with skill %s; "+
			"submit with a harness that can, or without skill", c.Harness, c.Skill)
	}
	for _, reviewer := range reviewers {
		if a, ok := sv.adapterNamed(reviewer.Harness); !ok {
			return outcome{}, reject("review harness %s is not configured on this supervisor", reviewer.Harness)
		} else if why := a.Caps().Refuses(adapter.LaunchSpec{Model: reviewer.Model,
			ReasoningEffort: reviewer.Effort}); why != "" {
			return outcome{}, reject("review: %s", why)
		}
	}
	c.ReviewHarness, c.ReviewModel, c.ReviewReasoningEffort = reviewHarness, reviewModel, reviewEffort
	root, err := devlane.RepoRoot(c.Repo)
	if err != nil {
		return outcome{}, reject("%v", err)
	}
	fetchURL, pushURL, err := devlane.Remotes(root)
	if err != nil {
		return outcome{}, reject("%v", err)
	}
	base := c.Base
	if base == "" {
		base = devlane.DefaultBranch(root)
	}
	if !devlane.ValidBranch(base) {
		return outcome{}, reject("bad base branch %q", base)
	}
	// Pinned here, so a remote added or removed later can't move the lane.
	// The pin and the base PR lookup can ask the forge, so they run off the
	// tick.
	pinned := func(ctx context.Context) (outcome, error) {
		base, err := devlane.PinBase(ctx, root, fetchURL, base)
		if err != nil {
			return outcome{}, reject("%v", err)
		}
		if kind == lane.KindDev && delivery == devlane.DeliverPR && devlane.ResolveBase(base).External() {
			return outcome{}, reject("base %s isn't a branch on origin, so a PR can't target it; "+
				"submit with delivery local or push instead", base)
		}
		l := &store.Lane{ID: ev.LaneID, Pack: kind, Title: c.Title, Task: c.Task, Repo: root, BaseBranch: base,
			Branch: "ak/" + ev.LaneID, Worktree: filepath.Join(sv.cfg.Home, "worktrees", ev.LaneID),
			WorktreeState: "none", Delivery: delivery, CreatedAt: sv.now(), Checks: c.Checks, NoChecks: c.NoChecks,
			Review: c.Review, OriginURL: fetchURL, PushURL: pushURL, Harness: c.Harness, PR: c.PR,
			Follow: c.Follow, Model: c.Model, ReviewHarness: c.ReviewHarness, ReviewModel: c.ReviewModel,
			ReasoningEffort: c.ReasoningEffort, ReviewReasoningEffort: c.ReviewReasoningEffort,
			ModelSource: c.ModelSource, EffortSource: c.EffortSource, WorkspaceID: c.WorkspaceID,
			ReviewCycle: store.ReviewCycle{Models: c.ReviewModels, Rounds: c.ReviewRounds}}
		if c.Skill != "" {
			// Kept in the lane's start map, which its first launch fills in.
			l.SkillsStart = reportStart(c.Skill)
		}
		if len(c.MovesMemory) > 0 {
			// The kernel archives the notes when it sees the PR merge, so the
			// lane must follow it, whatever the repo's setting says later.
			probe := *l
			probe.PRURL = "pending"
			if !sv.follows(&probe) {
				return outcome{}, reject("moves_memory needs a lane that follows its PR, since the kernel archives " +
					"the notes when it sees the PR merge: submit with follow on, on a forge the kernel can follow")
			}
			l.Follow = devlane.FollowOn
			key, err := memory.LaneKey(sv.S.DB, l)
			if err != nil {
				return outcome{}, reject("the repo has no memory key: %v", err)
			}
			if err := memory.CheckMoves(sv.S.DB, l.ID, key, c.MovesMemory); err != nil {
				return outcome{}, reject("%v", err)
			}
		}
		if kind != lane.KindDev || delivery != devlane.DeliverPR {
			return sv.recordSubmit(ev, c, l, "")
		}
		warning := ""
		pr, err := sv.cfg.Forge.FindPR(ctx, root, base)
		if err != nil {
			warning = ". Base PR lookup failed, so its follow status is unknown: " + clipLine(err.Error(), 400)
			sv.logf("lane %s: %s", l.ID, warning)
		} else if pr != nil && pr.State == "OPEN" {
			seen := devlane.DecodeFollowSeen(l.FollowSeen)
			seen.BasePRURL = pr.URL
			l.FollowSeen = seen.Encode()
		}
		return sv.recordSubmit(ev, c, l, warning)
	}
	if kind == lane.KindDev && delivery == devlane.DeliverPR || devlane.PinAsksOrigin(root, base) {
		return sv.commandIO(ev, pinned)
	}
	// No network here, though a timeout covers a remote added meanwhile.
	ctx, cancel := context.WithTimeout(sv.runCtx(), forgeTimeout)
	defer cancel()
	return pinned(ctx)
}

func (sv *Supervisor) recordSubmit(ev *store.Event, c Command, l *store.Lane, warning string) (outcome, error) {
	detail := fmt.Sprintf("%s lane, %s onto %s, delivery %s", l.Pack, l.Repo, l.BaseBranch, l.Delivery)
	if c.PR > 0 {
		detail += fmt.Sprintf(", PR #%d", c.PR)
	}
	if c.Harness != "" {
		detail += ", harness " + c.Harness
	}
	if c.Skill != "" {
		detail += ", skill " + c.Skill
	}
	if c.Follow != "" {
		detail += ", follow " + c.Follow
	}
	if len(c.MovesMemory) > 0 {
		detail += ", moves memory " + noteIDs(c.MovesMemory)
	}
	if hasVerify(c) {
		detail += "; checks " + laneChecks(l)
	}
	if c.Schedule != 0 {
		detail += fmt.Sprintf("; opened by schedule %d", c.Schedule)
	}
	notice, err := basePRNotice(sv.S.DB, l)
	if err != nil {
		return outcome{}, err
	}
	if url := devlane.DecodeFollowSeen(l.FollowSeen).BasePRURL; notice == "" && url != "" {
		notice = ". Base PR " + url + " is already followed"
	}
	where, err := workspaceNote(sv.S.DB, l.WorkspaceID)
	if err != nil {
		return outcome{}, err
	}
	return outcome{"queued lane " + l.ID + where + notice + warning, func(tx *sql.Tx) error {
		if err := store.InsertLane(tx, l); err != nil {
			return err
		}
		if err := store.BindLaneMemory(tx, l); err != nil {
			return err
		}
		if len(c.MovesMemory) > 0 {
			key, err := memory.LaneKey(tx, l)
			if err != nil {
				return err
			}
			if err := memory.TakeMoves(tx, l.ID, key, c.MovesMemory); err != nil {
				return err
			}
		}
		if c.Schedule != 0 {
			if err := store.ScheduleOpened(tx, c.Schedule); err != nil {
				return err
			}
		}
		return sv.move(tx, l, lane.Submit, lane.Captain, ev.ID, 0, detail+warning)
	}}, nil
}

// defaultTitle is the task's first line, cut at a word to fit a PR title.
func defaultTitle(task string) string {
	t := strings.SplitN(task, "\n", 2)[0]
	if len(t) <= 72 {
		return t
	}
	t = t[:69]
	if i := strings.LastIndex(t, " "); i > 40 {
		t = t[:i]
	}
	return strings.ToValidUTF8(t, "") + "..."
}

// leftBehind says what a lane's deliveries may have left on the forge for the
// user to close, from its effect rows, or "" when nothing. A handoff row is
// from a no-mistakes lane an older ak delivered.
func leftBehind(effs []store.Effect, branch string) string {
	var pr *store.Effect
	var pushed, mayPush, handed, mayHand bool
	for i, e := range effs {
		done := e.Status == "done"
		switch e.Kind {
		case "pr":
			if pr == nil || done {
				pr = &effs[i]
			}
		case "push":
			pushed, mayPush = pushed || done, mayPush || !done
		case "handoff":
			handed, mayHand = handed || done, mayHand || !done
		}
	}
	switch {
	case pr != nil && pr.Status == "done" && pr.ExternalID != "":
		return fmt.Sprintf("its delivery opened PR %s from %s; the PR and branch are left for the user to close", pr.ExternalID, branch)
	case pr != nil:
		return fmt.Sprintf("its delivery pushed %s and may have opened a PR for it; "+
			"the branch and any PR are left for the user to close", branch)
	case pushed:
		return fmt.Sprintf("its delivery pushed %s; the branch is left for the user to delete", branch)
	case mayPush:
		return fmt.Sprintf("its delivery may have pushed %s; a pushed branch is left for the user to delete", branch)
	case handed:
		return fmt.Sprintf("its delivery handed %s to no-mistakes, whose pipeline can push it and open a PR; "+
			"those are left for the user to close", branch)
	case mayHand:
		return fmt.Sprintf("its delivery may have handed %s to no-mistakes, whose pipeline can push it and open a PR; "+
			"those are left for the user to close", branch)
	}
	return ""
}

// cleanWorktree removes a finished lane's worktree once the guards show
// nothing in it would be lost, for the captain's cleanup and the kernel's
// after a merge, in event evID. A refusal comes back as a reject;
// l.WorktreeState says whether there was a worktree. The origin and landed
// checks run off the tick (see landedRead), so until they end it returns
// errDelivering.
func (sv *Supervisor) cleanWorktree(evID int64, l *store.Lane) (string, error) {
	if HasWorktree(l) {
		l.WorktreeState = "present"
	}
	if _, err := os.Stat(l.Worktree); l.WorktreeState == "present" && errors.Is(err, fs.ErrNotExist) {
		// A cleanup that died after removing the directory, or a removal by
		// hand. Nothing can check a branch left behind, so keep it.
		left, err := devlane.ForgetWorktree(l.Repo, l.Branch)
		if err != nil {
			return "", err
		}
		result := "worktree removed; lane closed"
		if left {
			result = fmt.Sprintf("worktree was already gone; branch %s kept; lane closed", l.Branch)
		}
		sv.dropScratch(l.ID)
		return result, nil
	}
	if l.WorktreeState == "present" && l.Pack == lane.KindReport {
		// No landed check: there is nothing to land, and the findings are in
		// the lane record. HEAD may be anywhere, since a reviewer may check
		// out the head it reviews. RemoveWorktree deletes the branch, so
		// files or commits the worker left that nothing else holds stop it.
		changes, kept, err := devlane.ReportChanges(devlane.LaneWorktree(l), l.Branch, l.StartAt)
		if err != nil {
			return "", reject("%v; fix that, or discard the lane to remove it anyway", err)
		}
		if changes != "" {
			return "", reject("the worktree has %s; discard the lane to remove it anyway", changes)
		}
		if err := removeChecked(l); err != nil {
			return "", err
		}
		if kept != "" {
			sv.dropScratch(l.ID)
			return fmt.Sprintf("worktree removed; %s kept; lane closed", kept), nil
		}
	} else if l.WorktreeState == "present" {
		res, err := sv.landedRead(evID, l)
		if err != nil {
			return "", err
		}
		if !res.Landed {
			return "", reject("not landed: %s; land it first (retry a cancelled or failed lane so it delivers), "+
				"or discard the lane", res.Reason)
		}
		if err := removeChecked(l); err != nil {
			return "", err
		}
	}
	result := "worktree removed; lane closed"
	if l.WorktreeState != "present" {
		result = "lane closed; it had no worktree"
	}
	sv.dropScratch(l.ID)
	return result, nil
}

// dropScratch removes the scratch dir an older kernel made for lane id, which
// goes with its worktree. A failure only logs, and the dir stays.
func (sv *Supervisor) dropScratch(id string) {
	n, err := housekeep.RemoveScratch(sv.cfg.Home, id)
	switch {
	case err != nil:
		sv.logf("lane %s: removing its scratch dir: %v", id, err)
	case n > 0:
		sv.logf("lane %s: removed its scratch dir %s (%s)", id, housekeep.ScratchDir(sv.cfg.Home, id), housekeep.HumanBytes(n))
	}
}

// removeChecked removes a worktree whose work the caller found landed or
// absent. A submodule's work is out of the kernel's sight: status may be set to
// ignore it, and its own branches and stashes go with the worktree. So the
// user checks it and discards the lane.
func removeChecked(l *store.Lane) error {
	subs, err := devlane.Submodules(devlane.LaneWorktree(l))
	if err != nil {
		return reject("%v; fix that, or discard the lane to remove it anyway", err)
	}
	if subs != "" {
		return reject("the worktree has submodules (%s), whose work the kernel doesn't check; "+
			"once the user has checked nothing in them is needed, discard the lane to remove it", subs)
	}
	repos, err := devlane.IgnoredRepos(devlane.LaneWorktree(l))
	if err != nil {
		return reject("%v; fix that, or discard the lane to remove it anyway", err)
	}
	if repos != "" {
		return reject("ignored paths in the worktree hold git repos (%s), whose work the kernel doesn't check; "+
			"once the user has checked nothing in them is needed, discard the lane to remove it", repos)
	}
	lease := devlane.LeaseOf(l)
	if devlane.DecodeFollowSeen(l.FollowSeen).Adopted {
		lease.Branch = ""
	}
	if err := devlane.ProviderFor(l).Release(context.Background(), lease, false); err != nil {
		if devlane.Locked(devlane.LaneWorktree(l)) {
			return reject("the worktree is locked; unlock it with git worktree unlock %s, then clean up again, "+
				"or discard the lane to remove it anyway", l.Worktree)
		}
		return reject("%v; discard the lane to remove it anyway", err)
	}
	return nil
}

// quoteWords quotes a worker's words in a reply to the captain.
func quoteWords(s string) string { return strconv.Quote(clipLine(s, 300)) }

// markSent finishes effect c.Effect, left at intent, as done on the user's
// word, and settles c.Event, the dead event that would send it again. It
// sends nothing: the user has seen the send happen, or chose not to repeat
// it (docs/design/kernel-app-split.md, After the split).
func (sv *Supervisor) markSent(ev *store.Event, c Command) (outcome, error) {
	dead, err := store.GetEvent(sv.S.DB, c.Event)
	if errors.Is(err, store.ErrNotFound) || err == nil && dead.Status != "dead" {
		return outcome{}, reject("event %d is not dead", c.Event)
	}
	if err != nil {
		return outcome{}, err
	}
	e, err := store.GetEffect(sv.S.DB, c.Effect)
	if errors.Is(err, store.ErrNotFound) {
		return outcome{}, reject("no effect %d", c.Effect)
	}
	if err != nil {
		return outcome{}, err
	}
	switch {
	case e.Status != "intent":
		return outcome{}, reject("effect %d is %s, not left at intent", e.ID, e.Status)
	case strings.TrimSuffix(dead.DedupKey, ":approved") != e.IdemKey:
		return outcome{}, reject("event %d doesn't send effect %d", dead.ID, e.ID)
	}
	// Both writes hold only if nothing moved since the reads above. If one
	// did, the commit fails, and the retry's reads refuse.
	return outcome{fmt.Sprintf("effect %d marked sent", e.ID), func(tx *sql.Tx) error {
		if err := store.MarkEffectSent(tx, sv.now(), e.ID); err != nil {
			return err
		}
		if err := store.Settle(tx, dead.ID, sv.now(), fmt.Sprintf("settled: event %d marked effect %d sent", ev.ID, e.ID)); err != nil {
			return err
		}
		return sv.auditLane(tx, e.LaneID, dead.RunID, ev.ID, "effect_marked_sent",
			fmt.Sprintf("effect %d %s marked sent; event %d %s settled", e.ID, e.Kind, dead.ID, dead.Type))
	}}, nil
}
