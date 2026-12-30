package devlane

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// CIJob is one job of a workflow run, at the run's latest attempt.
type CIJob struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Attempt int    `json:"run_attempt"`
	// Conclusion is GitHub's own (success, failure, cancelled and the
	// like), "" while the job runs.
	Conclusion string `json:"conclusion"`
	// Steps is each step's conclusion, "" for one that never finished.
	Steps []string `json:"steps"`
	// Notes are the job's annotation messages, read only when they can
	// decide RunnerLost.
	Notes []string `json:"-"`
}

// JobRerunner reads a workflow run's jobs and reruns one of them.
type JobRerunner interface {
	// RunJobs is workflow run runID's jobs at its latest attempt.
	RunJobs(ctx context.Context, dir, prURL string, runID int64) ([]CIJob, error)
	// RerunJob reruns job jobID of workflow run runID.
	RerunJob(ctx context.Context, dir, prURL string, runID, jobID int64) error
}

// runnerLossNotes are what GitHub's annotation on a job says when the
// runner, not the job's code, went away.
var runnerLossNotes = []string{
	"lost communication with the server",
	"was not acquired by runner",
}

// stepsRan reports whether any of j's steps ran, and whether one failed.
func (j CIJob) stepsRan() (ran, failed bool) {
	for _, s := range j.Steps {
		ran = ran || s != "" && s != "skipped"
		failed = failed || s == "failure"
	}
	return ran, failed
}

// needsNotes reports whether only j's annotations can tell RunnerLost.
func (j CIJob) needsNotes() bool {
	ran, failed := j.stepsRan()
	return !failed && (j.Conclusion == "failure" || j.Conclusion == "cancelled" && ran)
}

// RunnerLost reports whether j failed for its runner, not its code: it was
// cancelled before any step ran, or an annotation says the runner was lost
// and no step failed.
func (j CIJob) RunnerLost() bool {
	if ran, _ := j.stepsRan(); j.Conclusion == "cancelled" && !ran {
		return true
	}
	if !j.needsNotes() {
		return false
	}
	for _, n := range j.Notes {
		for _, s := range runnerLossNotes {
			if strings.Contains(strings.ToLower(n), s) {
				return true
			}
		}
	}
	return false
}

// Passed reports whether j ended without failing: a success, or a job
// skipped or neutral.
func (j CIJob) Passed() bool {
	switch j.Conclusion {
	case "success", "skipped", "neutral":
		return true
	}
	return false
}

// RunJobs reads workflow run runID's jobs at its latest attempt, and the
// annotations of each job whose loss RunnerLost can only tell from them.
func (g GH) RunJobs(ctx context.Context, dir, prURL string, runID int64) ([]CIJob, error) {
	host, repo, _, err := ParsePRURL(prURL)
	if err != nil {
		return nil, err
	}
	r := "repos/" + repo
	var jobs []CIJob
	if err := g.apiEach(ctx, dir, host, fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100", r, runID),
		`.jobs[] | {id, name, run_attempt, conclusion, steps: [.steps[]? | .conclusion]}`, func(v json.RawMessage) error {
			var j CIJob
			if err := json.Unmarshal(v, &j); err != nil {
				return err
			}
			jobs = append(jobs, j)
			return nil
		}); err != nil {
		return nil, err
	}
	for i := range jobs {
		if !jobs[i].needsNotes() {
			continue
		}
		if err := g.apiEach(ctx, dir, host, fmt.Sprintf("%s/check-runs/%d/annotations?per_page=100", r, jobs[i].ID),
			`.[] | {message}`, func(v json.RawMessage) error {
				var a struct{ Message string }
				if err := json.Unmarshal(v, &a); err != nil {
					return err
				}
				jobs[i].Notes = append(jobs[i].Notes, a.Message)
				return nil
			}); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}

// RerunJob reruns job jobID of workflow run runID, as the repo's account.
func (g GH) RerunJob(ctx context.Context, dir, prURL string, runID, jobID int64) error {
	host, repo, _, err := ParsePRURL(prURL)
	if err != nil {
		return err
	}
	_, err = g.run(ctx, dir, "run", "rerun", strconv.FormatInt(runID, 10), "--job", strconv.FormatInt(jobID, 10),
		"-R", host+"/"+repo)
	if err != nil && rateLimited(err.Error()) {
		err = fmt.Errorf("%w: %v", ErrRateLimited, err)
	}
	return err
}
