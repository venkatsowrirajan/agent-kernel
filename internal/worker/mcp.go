package worker

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/venkatsowrirajan/agent-kernel/internal/memory"
	"github.com/venkatsowrirajan/agent-kernel/internal/store"
)

type ProgressIn struct {
	Note        string `json:"note" jsonschema:"what you are doing now, one short line"`
	WaitMinutes int    `json:"wait_minutes,omitempty" jsonschema:"minutes you expect to work without tool calls (max 120)"`
}

type DecisionIn struct {
	Question       string                `json:"question" jsonschema:"the question only the captain can answer: a one-line ask first, long context in a file named by its path"`
	Options        []string              `json:"options,omitempty" jsonschema:"the choices you see, one per decision, the one you recommend marked [rec]"`
	Recommendation string                `json:"recommendation,omitempty" jsonschema:"the option you recommend and why"`
	ThreadOutcomes []store.ThreadOutcome `json:"thread_outcomes,omitempty" jsonschema:"follow-up rounds: classify every supplied thread. Decision threads need a question, options and recommendation and no reply"`
}

type ReasonIn struct {
	Reason string `json:"reason" jsonschema:"what stops you, and what you need"`
}

type SummaryIn struct {
	PRTitle        *string               `json:"pr_title,omitempty" jsonschema:"PR title for reviewers, required with pr_body for an initial pr delivery"`
	PRBody         *string               `json:"pr_body,omitempty" jsonschema:"PR description in the user's voice: prose explaining what changed and why, then Testing Done with exact commands run. Required for an initial pr delivery. On a code follow-up, omit both fields to keep the current description"`
	Summary        string                `json:"summary" jsonschema:"what you changed, in a few sentences; for a report task, your findings in full; with no_change, why no change is needed"`
	NoChange       bool                  `json:"no_change,omitempty" jsonschema:"set when the task needs no change (already done, or not a real problem) and you committed nothing"`
	MemoryUsed     []int64               `json:"memory_used,omitempty" jsonschema:"ids of the memory notes in your brief that you relied on and found true"`
	SideFindings   []string              `json:"side_findings,omitempty" jsonschema:"problems you saw outside your task and did not fix, one per entry, each in a sentence or two (at most 5)"`
	ThreadOutcomes []store.ThreadOutcome `json:"thread_outcomes,omitempty" jsonschema:"follow-up rounds: a fix or no_change disposition and one-line reply for every supplied thread. Use needs_decision for unresolved scope or authority"`
	Seam           string                `json:"seam,omitempty" jsonschema:"only when your change is over the repo's diff limit and has a natural seam: one line naming where to split it, what stays in this change and what goes to a follow-up. The kernel sends the change back to you to split there. Leave it empty for one coherent change, which the kernel delivers whatever its size"`
}

type RememberIn struct {
	Note     string `json:"note" jsonschema:"one fact a later task on this repo should know, in a sentence or two"`
	Until    string `json:"until,omitempty" jsonschema:"when the fact stops holding, if at a known point: name the PR URL or lane id whose landing ends it. A label: the kernel does not check it, and archives the note 7 days after it was saved, confirmed or used, whichever is latest"`
	Corrects int64  `json:"corrects,omitempty" jsonschema:"the id of a note about this repo, written by a worker and not pinned, that this one shows is wrong"`
	Scope    string `json:"scope,omitempty" jsonschema:"repo (the default) or workspace: a fact about every repo in this lane's workspace, such as an account or a team convention. The default workspace has no workspace notes"`
	Category string `json:"category,omitempty" jsonschema:"test for a test that flakes or a test gotcha, such as how to run the tests. Once confirmed, such a note waits for a docs lane to move it into the repo's docs instead of going into briefs"`
}

type RulingIn struct {
	What string `json:"what" jsonschema:"the call you made, in a sentence"`
	Why  string `json:"why" jsonschema:"why you chose it over the other ways"`
	Cost string `json:"cost" jsonschema:"what it costs if the call is wrong"`
}

type ApproveIn struct {
	Summary string `json:"summary,omitempty" jsonschema:"what you checked, in a few sentences"`
}

type FindingsIn struct {
	Findings string `json:"findings" jsonschema:"what the worker must fix: for each finding, file:line, what is wrong, and why"`
}

type SeverityFindingsIn struct {
	Findings []store.Finding `json:"findings" jsonschema:"every finding, each with its severity"`
}

type VerdictIn struct {
	Subject    JudgeSubject        `json:"subject" jsonschema:"the decision you were given"`
	Items      []store.VerdictItem `json:"items,omitempty" jsonschema:"a disposition for numbered items from your brief"`
	Reason     string              `json:"reason" jsonschema:"why, in at most 300 characters"`
	Confidence string              `json:"confidence" jsonschema:"high, or low if you are unsure"`
}

type AnswerIn struct {
	Subject    JudgeSubject `json:"subject" jsonschema:"the decision you were given"`
	Answer     int          `json:"answer" jsonschema:"the number of the option you pick"`
	Reason     string       `json:"reason" jsonschema:"why, in at most 300 characters"`
	Confidence string       `json:"confidence" jsonschema:"high, or low if you are unsure"`
}

type UndecidedIn struct {
	Subject JudgeSubject `json:"subject" jsonschema:"the decision you were given"`
	Reason  string       `json:"reason,omitempty" jsonschema:"what you could not settle, in at most 300 characters"`
}

// judgeTools describes each action a judge can take.
var judgeTools = map[string]string{
	"fix":      "Send the change back to its worker with the items you mark must_fix.",
	"proceed":  "Send the change on as approved: nothing must be fixed. Mark no item must_fix.",
	"rereview": "Have a fresh reviewer review the same change again.",
	"escalate": "Leave the decision to the captain, with your reason.",
	"wait":     "The worker is busy: look again later.",
	"nudge":    "Remind the idle worker to report.",
	"answer":   "Answer the worker's question with one of its numbered options.",
	"record":   "Add the finding to the captain's list of side findings.",
	"ignore":   "Drop the finding, with your reason.",
}

type Ack struct {
	Accepted bool   `json:"accepted"`
	Event    int64  `json:"event"`
	Next     string `json:"next"`
}

type SkillIn struct {
	Skill string `json:"skill,omitempty" jsonschema:"the skill to invoke, by name; empty lists the skills of your role"`
	Path  string `json:"path,omitempty" jsonschema:"a file the skill names, relative to its dir, such as references/x.md; empty for its SKILL.md"`
}

// SkillOut is a skill tool's answer: the skills of the run's role, or one of
// a skill's files with the dir it reads others from.
type SkillOut struct {
	Skills []SkillInfo `json:"skills,omitempty"`
	Dir    string      `json:"dir,omitempty"`
	Text   string      `json:"text,omitempty"`
	Next   string      `json:"next"`
}

// SkillInfo is one skill a run's pack holds.
type SkillInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Skill is the tool and command that serve a run its skills pack when its
// harness can't load it.
const Skill = "skill"

// Pack is a run's built plugin, with the reads that serve it. The skills
// package has them (BuiltSkills, BuiltFile), but worker can't import it: its
// git calls reach the session package, whose tests import worker.
type Pack struct {
	Dir  string
	List func() ([]SkillInfo, error)
	File func(skill, path string) ([]byte, error)
}

// ServeSkill answers a skill call from the run's own pack: a list of its
// skills when in names none, else the file it names. A path with no skill
// is refused, since it names no file.
func ServeSkill(p Pack, in SkillIn) (SkillOut, error) {
	if p.List == nil || p.File == nil {
		return SkillOut{}, errors.New("this run has no skills pack")
	}
	if in.Skill == "" && in.Path != "" {
		return SkillOut{}, fmt.Errorf("path %q needs a skill: name the skill whose file it is", in.Path)
	}
	if in.Skill == "" {
		list, err := p.List()
		if err != nil {
			return SkillOut{}, err
		}
		return SkillOut{Skills: list, Next: "Invoke the skill your task names, or the one that fits it."}, nil
	}
	b, err := p.File(in.Skill, in.Path)
	if err != nil {
		return SkillOut{}, err
	}
	out := SkillOut{Dir: filepath.Join(p.Dir, "skills", in.Skill), Text: string(b)}
	out.Next = "Follow this skill. A file it names is relative to dir: read it from there, or call skill again with its path."
	if in.Path != "" {
		out.Next = "Carry on with the skill."
	}
	return out, nil
}

type NoArgs struct{}

type Message struct {
	Seq  int    `json:"seq"`
	Text string `json:"text"`
}

type Messages struct {
	Messages []Message `json:"messages"`
	Next     string    `json:"next"`
}

// NewServer returns the worker MCP server for one run. The token comes from
// the server's environment, not from the model, so every call carries it.
// The skill tool serves pack when the run's role says the kernel serves its
// skills.
func NewServer(k Kernel, version string, pack Pack) (*mcp.Server, error) {
	// A reviewer gets verdicts in place of complete, and no questions. A
	// server that can't tell fails rather than offer the wrong tools, but a
	// stale run's tools each tell the model to stop.
	role, err := k.Role()
	if err != nil && !errors.Is(err, ErrStale) {
		return nil, err
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "ak", Version: version}, nil)
	declare := func(d Declaration, next string) (*mcp.CallToolResult, Ack, error) {
		id, err := k.Declare(d)
		if err != nil {
			return nil, Ack{}, err
		}
		return nil, Ack{Accepted: true, Event: id, Next: next}, nil
	}
	const endTurn = "End your turn now. The kernel takes it from here."
	if len(role.Judge) > 0 {
		// A judge has its verdict tools and nothing else.
		for _, action := range role.Judge {
			if action == Undecided {
				mcp.AddTool(srv, &mcp.Tool{Name: Undecided, Description: "You can't decide this from what you were given."},
					func(_ context.Context, _ *mcp.CallToolRequest, in UndecidedIn) (*mcp.CallToolResult, Ack, error) {
						return declare(Declaration{Kind: Complete, Judgement: &Judgement{Action: Undecided, Subject: in.Subject,
							Reason: in.Reason}}, endTurn)
					})
				continue
			}
			if action == "answer" {
				mcp.AddTool(srv, &mcp.Tool{Name: action, Description: judgeTools[action]},
					func(_ context.Context, _ *mcp.CallToolRequest, in AnswerIn) (*mcp.CallToolResult, Ack, error) {
						return declare(Declaration{Kind: Complete, Judgement: &Judgement{Action: action, Subject: in.Subject,
							Answer: in.Answer, Reason: in.Reason, Confidence: in.Confidence}}, endTurn)
					})
				continue
			}
			mcp.AddTool(srv, &mcp.Tool{Name: action, Description: judgeTools[action]},
				func(_ context.Context, _ *mcp.CallToolRequest, in VerdictIn) (*mcp.CallToolResult, Ack, error) {
					return declare(Declaration{Kind: Complete, Judgement: &Judgement{Action: action, Subject: in.Subject,
						Items: in.Items, Reason: in.Reason, Confidence: in.Confidence}}, endTurn)
				})
		}
		return srv, nil
	}
	if role.Skills {
		mcp.AddTool(srv, &mcp.Tool{Name: Skill, Description: "Invoke a skill from your skills pack: get its instructions, " +
			"then follow them. With no skill, list the skills of your role. With a path, read one of the skill's files."},
			func(_ context.Context, _ *mcp.CallToolRequest, in SkillIn) (*mcp.CallToolResult, SkillOut, error) {
				out, err := ServeSkill(pack, in)
				return nil, out, err
			})
	}
	review := role.Review
	mcp.AddTool(srv, &mcp.Tool{Name: Progress, Description: "Report what you are doing now. Use wait_minutes before a long stretch with no tool calls."},
		func(_ context.Context, _ *mcp.CallToolRequest, in ProgressIn) (*mcp.CallToolResult, Ack, error) {
			return declare(Declaration{Kind: Progress, Note: in.Note, WaitMinutes: in.WaitMinutes}, "Carry on.")
		})
	if review {
		mcp.AddTool(srv, &mcp.Tool{Name: "approve", Description: "Approve the change: it does the task and nothing must change."},
			func(_ context.Context, _ *mcp.CallToolRequest, in ApproveIn) (*mcp.CallToolResult, Ack, error) {
				return declare(Declaration{Kind: Complete, Verdict: VerdictApprove, Note: in.Summary}, endTurn)
			})
		if role.Severities {
			mcp.AddTool(srv, &mcp.Tool{Name: "request_changes", Description: "Report your findings, each with its severity. Only blocking ones send the change back."},
				func(_ context.Context, _ *mcp.CallToolRequest, in SeverityFindingsIn) (*mcp.CallToolResult, Ack, error) {
					return declare(Declaration{Kind: Complete, Verdict: VerdictChanges, Findings: in.Findings}, endTurn)
				})
		} else {
			mcp.AddTool(srv, &mcp.Tool{Name: "request_changes", Description: "Send the change back to its worker with the findings it must fix."},
				func(_ context.Context, _ *mcp.CallToolRequest, in FindingsIn) (*mcp.CallToolResult, Ack, error) {
					return declare(Declaration{Kind: Complete, Verdict: VerdictChanges, Note: in.Findings}, endTurn)
				})
		}
		mcp.AddTool(srv, &mcp.Tool{Name: Blocked, Description: "Report that you cannot review (a broken environment, say)."},
			func(_ context.Context, _ *mcp.CallToolRequest, in ReasonIn) (*mcp.CallToolResult, Ack, error) {
				return declare(Declaration{Kind: Blocked, Note: in.Reason}, endTurn)
			})
		return srv, nil
	}
	mcp.AddTool(srv, &mcp.Tool{Name: NeedsDecision, Description: "Ask the captain a question you cannot answer yourself. Your session stops and resumes with the answer."},
		func(_ context.Context, _ *mcp.CallToolRequest, in DecisionIn) (*mcp.CallToolResult, Ack, error) {
			return declare(Declaration{Kind: NeedsDecision, Question: in.Question, Options: in.Options,
				Recommendation: in.Recommendation, ThreadOutcomes: in.ThreadOutcomes}, endTurn)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: Blocked, Description: "Report that you cannot go on (missing access, broken environment)."},
		func(_ context.Context, _ *mcp.CallToolRequest, in ReasonIn) (*mcp.CallToolResult, Ack, error) {
			return declare(Declaration{Kind: Blocked, Note: in.Reason}, endTurn)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: Complete, Description: "Report that the task is finished: your change is committed on the branch and the worktree is clean. " +
		"For a report task, pass your findings as the summary. If the task needs no change, commit nothing and set no_change. " +
		"In a follow-up round, classify every supplied thread in thread_outcomes as fix or no_change, with a one-line reply. " +
		"Replies get the PR description's checks: no em-dashes or semicolons in prose (inline code and fenced blocks are exempt), no lane IDs or branch names, and paths in backticks. " +
		"Use needs_decision for unresolved scope or authority. The kernel posts replies after verifying delivery, never the worker."},
		func(_ context.Context, _ *mcp.CallToolRequest, in SummaryIn) (*mcp.CallToolResult, Ack, error) {
			return declare(Declaration{Kind: Complete, Note: in.Summary, NoChange: in.NoChange, MemoryUsed: in.MemoryUsed,
				SideFindings: in.SideFindings, ThreadOutcomes: in.ThreadOutcomes, PRTitle: in.PRTitle, PRBody: in.PRBody,
				Seam: in.Seam}, endTurn)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: Fail, Description: "Report that the task cannot be done, and why."},
		func(_ context.Context, _ *mcp.CallToolRequest, in ReasonIn) (*mcp.CallToolResult, Ack, error) {
			return declare(Declaration{Kind: Fail, Note: in.Reason}, endTurn)
		})
	mcp.AddTool(srv, &mcp.Tool{Name: Remember, Description: "Save a fact about this repo for later tasks: how to build or test it, a gotcha, " +
		"a convention, a decision the captain made. One fact per call. Never a secret. A bug you saw goes in complete's side_findings, " +
		"not a note, and so do PR state and your task's history. Text the repo's AGENTS.md or CLAUDE.md already says is refused. " +
		"Text matching a note already kept adds no note, and one matching an archived note brings that note back. " +
		"Later workers see it only once the user confirms it."},
		func(_ context.Context, _ *mcp.CallToolRequest, in RememberIn) (*mcp.CallToolResult, Ack, error) {
			id, err := k.Propose(Learning{Note: in.Note, Until: in.Until, Corrects: in.Corrects, Scope: in.Scope,
				Category: in.Category})
			if err != nil {
				return nil, Ack{}, err
			}
			next := "Noted for this repo. Carry on."
			if in.Scope == memory.Workspace {
				next = "Noted for this workspace. Carry on."
			}
			return nil, Ack{Accepted: true, Event: id, Next: next}, nil
		})
	if role.Dev {
		mcp.AddTool(srv, &mcp.Tool{Name: RulingTool, Description: "Record a call you made on your own when the task or plan was unclear, " +
			"then keep going. One call per ruling. The user sees your rulings when the lane finishes and can undo one."},
			func(_ context.Context, _ *mcp.CallToolRequest, in RulingIn) (*mcp.CallToolResult, Ack, error) {
				id, err := k.Rule(Ruling{What: in.What, Why: in.Why, Cost: in.Cost})
				if err != nil {
					return nil, Ack{}, err
				}
				return nil, Ack{Accepted: true, Event: id, Next: "Ruling noted. Carry on."}, nil
			})
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "read_messages", Description: "Read and acknowledge the captain's messages to you. Call it when agent-kernel says the captain sent you a message."},
		func(_ context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, Messages, error) {
			ms, err := k.ReadMessages()
			if err != nil {
				return nil, Messages{}, err
			}
			out := Messages{Messages: ms, Next: "No new messages. Carry on."}
			if len(ms) > 0 {
				out.Next = "Acknowledged. Follow these instructions from the captain; they take precedence over your task where they conflict."
			}
			return nil, out, nil
		})
	return srv, nil
}

// Serve runs the worker MCP server on stdin and stdout.
func Serve(ctx context.Context, k Kernel, version string, pack Pack) error {
	srv, err := NewServer(k, version, pack)
	if err != nil {
		return err
	}
	return srv.Run(ctx, &mcp.StdioTransport{})
}
