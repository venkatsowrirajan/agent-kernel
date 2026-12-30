package supervisor

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode"

	"github.com/venkatsowrirajan/agent-kernel/internal/adapter"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
	"github.com/venkatsowrirajan/agent-kernel/internal/transcript"
)

// AuditModelMismatch is the audit action for a run whose transcript shows a
// model other than the full model ID the kernel launched it with, or a
// change of model while it ran. Its detail says what differed. The kernel
// only records it: the run went on.
const AuditModelMismatch = "model_mismatch"

// harvestJob reads one ended run's transcript off the tick.
type harvestJob struct {
	cancel context.CancelFunc
	done   chan struct{}
	run    store.Run
	usage  *transcript.Usage
}

// harvest reads the usage of runs that ended, one at a time. A read runs off
// the tick, since a transcript can be tens of megabytes: the tick that
// finds it done stores its row, and the same tick starts the next one. Each
// run is read once, and a restart picks up the runs not read yet. Nothing
// here fails the tick: a read that goes wrong stores a missing or partial
// row, and a store error is logged and tried again on the next tick.
func (sv *Supervisor) harvest() {
	if j := sv.harvesting; j != nil {
		select {
		case <-j.done:
		default:
			return
		}
		sv.harvesting = nil
		if err := sv.saveUsage(&j.run, j.usage); err != nil {
			sv.logf("run %d: storing its usage: %v", j.run.ID, err)
			return
		}
	}
	h, err := store.NextHarvest(sv.S.DB)
	if err != nil {
		sv.logf("finding runs to read usage from: %v", err)
		return
	}
	if h == nil {
		return
	}
	format, ok := sv.transcriptFormat(h.Run.Adapter)
	if !ok {
		u := &transcript.Usage{Status: transcript.UsageMissing,
			Detail: fmt.Sprintf("no harness named %s reads transcripts now", h.Run.Adapter)}
		if err := sv.saveUsage(&h.Run, u); err != nil {
			sv.logf("run %d: storing its usage: %v", h.Run.ID, err)
		}
		return
	}
	ctx, cancel := context.WithCancel(sv.runCtx())
	j := &harvestJob{cancel: cancel, done: make(chan struct{}), run: h.Run}
	sv.harvesting = j
	read, path, from, to := sv.cfg.ReadUsage, h.Run.Transcript, h.From, h.Run.EndedAt
	go func() {
		defer close(j.done)
		defer cancel()
		j.usage = read(ctx, path, format, from, to)
	}()
}

// transcriptFormat is the transcript format of the harness named name.
func (sv *Supervisor) transcriptFormat(name string) (transcript.Format, bool) {
	a, ok := sv.adapterNamed(name)
	if !ok {
		return "", false
	}
	t, ok := a.(adapter.Transcripter)
	if !ok {
		return "", false
	}
	return transcript.Format(t.TranscriptFormat()), true
}

// stopHarvest stops a running read and waits for it to end. Its run is read
// again by the next supervisor.
func (sv *Supervisor) stopHarvest() {
	if j := sv.harvesting; j != nil {
		j.cancel()
		<-j.done
		sv.harvesting = nil
	}
}

// saveUsage stores run r's usage and the skills it used, and the first
// time, a model_mismatch audit row when the transcript shows one.
func (sv *Supervisor) saveUsage(r *store.Run, u *transcript.Usage) error {
	row := &store.RunUsage{RunID: r.ID, Status: u.Status, Detail: u.Detail, Model: u.Model, Effort: u.Effort,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens, CostEstUSD: u.CostUSD, NanoAIU: u.NanoAIU,
		PremiumRequests: u.PremiumRequests, Compactions: u.Compactions, ReadAt: sv.now()}
	for _, c := range u.ModelChanges {
		row.ModelChanges = append(row.ModelChanges, c.String())
	}
	return sv.S.Tx(func(tx *sql.Tx) error {
		saved, err := store.SaveRunUsage(tx, row)
		if err != nil || !saved {
			return err
		}
		skills := make([]store.RunSkill, len(u.Skills))
		for i, s := range u.Skills {
			skills[i] = store.RunSkill{RunID: r.ID, Source: store.SkillsFromTranscript, Seq: i, Skill: s.Skill,
				Plugin: s.Plugin, How: s.How, OK: s.OK, At: s.At}
		}
		if err := store.SaveRunSkills(tx, skills); err != nil {
			return err
		}
		why := modelMismatch(r.Model, u)
		if why == "" {
			return nil
		}
		// Before and after stay empty: on a lane's row they are its state, and
		// the lane didn't move.
		return store.Audit(tx, store.AuditRow{At: sv.now(), Actor: "kernel", LaneID: r.LaneID, RunID: r.ID,
			Action: AuditModelMismatch, Detail: why})
	})
}

// modelMismatch says how the model in a run's transcript differs from the
// model the kernel launched it with, or "". Only a full model ID is
// compared: an alias such as opus never matches the ID it resolves to. A
// change of model during the run counts whatever was asked for.
func modelMismatch(asked string, u *transcript.Usage) string {
	var why []string
	if id := strings.TrimSpace(asked); fullModelID(id) && u.Model != "" && modelID(id) != u.Model {
		why = append(why, fmt.Sprintf("asked for %s, the transcript shows %s", asked, u.Model))
	}
	for _, c := range u.ModelChanges {
		why = append(why, "the model changed: "+c.String())
	}
	return strings.Join(why, "; ")
}

// modelID drops a context suffix such as [1m], which the harness takes but
// the provider doesn't report.
func modelID(m string) string {
	if i := strings.IndexByte(m, '['); i > 0 {
		return m[:i]
	}
	return m
}

// fullModelID reports whether m names one model version, like
// claude-opus-5-6 or gpt-6.1-sol, rather than an alias like opus.
func fullModelID(m string) bool {
	m = modelID(m)
	return strings.Contains(m, "-") && strings.IndexFunc(m, unicode.IsDigit) >= 0
}

// mismatchItems are the model_mismatch audit rows of the last NewsWindow,
// one item each. The model names come from the transcript, which the
// worker can write, so they are its words.
func mismatchItems(q store.Q, views []LaneView, now int64) ([]AttentionItem, error) {
	after, err := store.AuditBefore(q, now-NewsWindow)
	if err != nil {
		return nil, err
	}
	rows, err := store.AuditSince(q, after, AuditModelMismatch)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	byID := map[string]*LaneView{}
	for i := range views {
		byID[views[i].ID] = &views[i]
	}
	var items []AttentionItem
	for _, a := range rows {
		v := byID[a.LaneID]
		if v == nil {
			continue
		}
		items = append(items, AttentionItem{Key: fmt.Sprintf("%s:%d", AttnModelMismatch, a.ID), Kind: AttnModelMismatch,
			Lane: v, Judge: &JudgeItem{Lead: fmt.Sprintf("run %d didn't run on the model it asked for", a.RunID),
				Words: a.Detail}})
	}
	return items, nil
}
