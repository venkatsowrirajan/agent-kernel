package supervisor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/venkatsowrirajan/agent-kernel/internal/devlane"
	"github.com/venkatsowrirajan/agent-kernel/internal/lane"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

// AuditReviewLog says what became of a report lane's review-log entry.
const AuditReviewLog = "review_log"

type reviewLog struct {
	PR    int    `json:"pr"`
	Head  string `json:"head"`
	Entry string `json:"entry"` // sanitized, so data even in ak.db
}

// queueReviewLog queues the copy of the review-log entry in findings, which
// report lane l wrote about its PR, or records why there is none.
func (sv *Supervisor) queueReviewLog(tx *sql.Tx, l *store.Lane, runID, evID int64, findings string) error {
	if l.Pack != lane.KindReport || l.PR <= 0 {
		return nil
	}
	e, err := devlane.ParseReviewLog(findings)
	if err == nil && !strings.HasPrefix(l.StartAt, e.Head) {
		err = fmt.Errorf("the review-log entry names head %s, not the reviewed head %s", e.Head, short(l.StartAt))
	}
	if err != nil {
		return sv.audit(tx, l, runID, evID, AuditReviewLog, fmt.Sprintf("PR #%d description not updated: %v", l.PR, err))
	}
	_, _, err = store.InsertEvent(tx, sv.now(), store.NewEvent{Source: "kernel", Type: "kernel.review_log", LaneID: l.ID, RunID: runID,
		DedupKey: "review-log:" + l.ID + ":" + l.StartAt, Payload: reviewLog{PR: l.PR, Head: l.StartAt, Entry: e.Text}})
	return err
}

// reviewLogPR is the URL of PR n when a lane of l's repo delivered, follows
// or adopted it, or why the kernel won't edit it.
func reviewLogPR(q store.Q, l *store.Lane, n int) (url, why string, err error) {
	err = q.QueryRow(`SELECT pr_url FROM lanes WHERE repo = ? AND id != ? AND pr_url LIKE ? ORDER BY updated_at DESC LIMIT 1`,
		l.Repo, l.ID, fmt.Sprintf("%%/pull/%d", n)).Scan(&url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Sprintf("the kernel did not deliver, follow or adopt PR #%d, so it leaves its description alone", n), nil
	}
	return url, "", err
}

// reviewLogEvent copies a queued review-log entry into the PR description,
// off the tick, sharing the forge's rate-limit hold and write slots.
func (sv *Supervisor) reviewLogEvent(ev *store.Event) (outcome, error) {
	job := sv.deliveries[ev.ID]
	if job == nil {
		l, err := store.GetLane(sv.S.DB, ev.LaneID)
		if err != nil {
			return outcome{}, err
		}
		var p reviewLog
		if err := json.Unmarshal(ev.Payload, &p); err != nil {
			return outcome{}, reject("invalid review log: %v", err)
		}
		skip := func(why string) (outcome, error) {
			return outcome{"review log skipped", func(tx *sql.Tx) error {
				return sv.audit(tx, l, ev.RunID, ev.ID, AuditReviewLog, fmt.Sprintf("PR #%d description not updated: %s", p.PR, why))
			}}, nil
		}
		f, ok := sv.cfg.Forge.(devlane.PRBodyEditor)
		if !ok {
			return skip("this kernel's forge cannot edit PR descriptions")
		}
		url, why, err := reviewLogPR(sv.S.DB, l, p.PR)
		if err != nil {
			return outcome{}, err
		}
		if why != "" {
			return skip(why)
		}
		if sv.now() < sv.forgeHold || sv.forgeBusy() >= forgeParallel || sv.prWriting(url) {
			if err := store.Defer(sv.S.DB, ev.ID, sv.owner, max(sv.now()+1, sv.forgeHold)); err != nil {
				return outcome{}, err
			}
			return outcome{}, errDelivering
		}
		ctx, cancel := context.WithTimeout(sv.runCtx(), forgeTimeout)
		job = &deliverJob{lane: l.ID, forgeWrite: true, prURL: url, cancel: cancel, done: make(chan struct{})}
		job.phase.Store(jobPushing)
		sv.deliveries[ev.ID] = job
		repo, id := l.Repo, l.ID
		go func() {
			defer close(job.done)
			defer cancel()
			job.res.note, job.res.err = writeReviewLog(ctx, f, repo, url, id, p)
		}()
		return outcome{}, errDelivering
	}
	if !job.ended() {
		return outcome{}, errDelivering
	}
	delete(sv.deliveries, ev.ID)
	sv.forgeResult(job.res.err)
	if job.res.err != nil {
		return outcome{}, job.res.err
	}
	note := job.res.note
	return outcome{"review log: " + note, func(tx *sql.Tx) error {
		return sv.auditLane(tx, ev.LaneID, ev.RunID, ev.ID, AuditReviewLog, note)
	}}, nil
}

// writeReviewLog reads the PR's description fresh and writes back lane's
// entry, replacing a shown review only with one of the PR's head or a
// later head. It returns what it did.
func writeReviewLog(ctx context.Context, f devlane.PRBodyEditor, repo, url, laneID string, p reviewLog) (string, error) {
	e, err := devlane.ParseReviewLog(devlane.ReviewLogStart + "\n" + p.Entry + "\n" + devlane.ReviewLogEnd)
	if err != nil {
		return fmt.Sprintf("%s description not updated: %v", url, err), nil
	}
	pr, err := f.PRDescription(ctx, repo, url)
	if err != nil {
		return "", err
	}
	if pr.State != "OPEN" {
		return fmt.Sprintf("%s is %s; its description is left as it is", url, strings.ToLower(pr.State)), nil
	}
	_, _, shown, ok, err := devlane.ReviewSection(pr.Body)
	if err != nil {
		return fmt.Sprintf("%s description not updated: %v", url, err), nil
	}
	switch {
	case ok && shown.Lane == laneID && shown.Head == p.Head:
		return fmt.Sprintf("%s description already shows this review of %s", url, short(p.Head)), nil
	case ok && p.Head != pr.HeadRefOid && !devlane.OlderHead(ctx, repo, shown.Head, p.Head):
		return fmt.Sprintf("%s description not updated: %s is not the PR's head and not newer than the shown review of %s",
			url, short(p.Head), short(shown.Head)), nil
	}
	body, _, err := devlane.UpsertReview(pr.Body, laneID, p.Head, e)
	if err != nil {
		return fmt.Sprintf("%s description not updated: %v", url, err), nil
	}
	if err := f.EditPRBody(ctx, repo, url, body); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s description shows the review of %s", url, short(p.Head)), nil
}
