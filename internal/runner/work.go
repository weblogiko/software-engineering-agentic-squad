package runner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

// Agent names as the Hub's enabled_agents list and the Run Ledger know them.
const (
	AgentImplementation = "implementation-go"
	AgentReviewer       = "reviewer"
)

// DefaultMaxRuns bounds how many Agent Runs one Sweep starts.
const DefaultMaxRuns = 3

// Workers builds the Agents for a repo. A Sweep with no Workers only reads.
type Workers struct {
	For     func(repo, stack string, gh *github.Client) (*Implementer, *Reviewer, error)
	MaxRuns int
}

// WorkSummary counts what a Sweep did with open squad PRs. Counts only: PR
// text is untrusted and stays out of logs and summaries.
type WorkSummary struct {
	Looked     int `json:"looked"`
	Reviews    int `json:"reviews"`
	Revisions  int `json:"revisions"`
	Waiting    int `json:"waiting"`
	NeedsHuman int `json:"needs_human"`
	Refused    int `json:"refused"`
	Failed     int `json:"failed"`
}

var ticketRe = regexp.MustCompile(`(?m)^Implements ([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)#([0-9]{1,9})\.`)

// ticketOf finds the Ticket a squad PR implements. The PR must be the
// Runner's own, on the branch the Runner would name for that Ticket, in the
// same repo: a PR that merely claims a Ticket in its text is not trusted.
func ticketOf(pr github.PR, d github.PRDetail, self, repo string) (Ticket, int, bool) {
	if !strings.EqualFold(pr.Author, self) || !strings.HasPrefix(pr.HeadRef, "squad/") {
		return Ticket{}, 0, false
	}
	m := ticketRe.FindStringSubmatch(d.Body)
	if m == nil || !strings.EqualFold(m[1], repo) {
		return Ticket{}, 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return Ticket{}, 0, false
	}
	key := m[1] + "#" + m[2]
	if BranchFor(key) != pr.HeadRef {
		return Ticket{}, 0, false
	}
	return Ticket{Key: key}, n, true
}

const maxFeedback = 20000

// feedbackFor gathers what the next Implementation Run must address: every
// comment after the Runner's last push entry (the Reviewer's findings and
// anything a human said). Untrusted text; it goes into a fence.
func feedbackFor(d github.PRDetail, self string, ci trail.CI) string {
	start := 0
	for i, c := range d.Comments {
		if h, ok := trail.Parse(c.Body); ok && strings.EqualFold(c.Author, self) && h.Agent == trail.Implementation && h.Kind == trail.KindPush {
			start = i + 1
		}
	}
	var b strings.Builder
	if ci == trail.CIFailed {
		b.WriteString("CI is failing on the current head of the branch. Find out why and fix it.\n\n")
	}
	for _, c := range d.Comments[start:] {
		who := c.Author
		if strings.EqualFold(who, self) {
			if h, ok := trail.Parse(c.Body); ok {
				who = "the " + h.Agent + " (round " + strconv.Itoa(h.Round) + ")"
			}
		}
		fmt.Fprintf(&b, "From %s:\n%s\n\n", who, strings.TrimSpace(c.Body))
		if b.Len() > maxFeedback {
			break
		}
	}
	out := b.String()
	if len(out) > maxFeedback {
		out = out[:maxFeedback] + "\n[truncated]"
	}
	return out
}

// work looks at every open squad PR of the active repos and does what routing
// says: review it, revise it, or leave it to a human. It stops starting Runs
// when the Hub says the Sweep has used its budget or Run allowance.
func (s *Sweep) work(ctx context.Context, sweepID string, gh *github.Client, active []string, repos []api.RepoRef) WorkSummary {
	stack := map[string]string{}
	for _, r := range repos {
		stack[r.FullName] = r.Stack
	}
	var sum WorkSummary
	w := s.Workers
	max := w.MaxRuns
	if max <= 0 {
		max = DefaultMaxRuns
	}
	viewer, err := gh.Viewer(ctx)
	if err != nil {
		s.say("Could not read the Runner's GitHub login; no PRs were worked on.")
		s.Log.Warn("viewer", "err", err)
		return sum
	}
	started := 0
	for _, repo := range active {
		impl, rev, err := w.For(repo, stack[repo], gh)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		prs, _, err := gh.OpenPRs(ctx, repo)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		for _, pr := range prs {
			if ctx.Err() != nil || started >= max {
				return sum
			}
			if !strings.HasPrefix(pr.HeadRef, "squad/") || !strings.EqualFold(pr.Author, viewer.Login) {
				continue
			}
			sum.Looked++
			d, err := gh.PRDetail(ctx, repo, pr.Number)
			var dec trail.Decision
			switch {
			case errors.Is(err, github.ErrTooLong):
				dec = trail.Decision{Action: trail.ActNeedsHuman, Reason: "the PR has too many comments to read in full"}
			case err != nil:
				sum.Failed++
				s.Log.Warn("read PR", "repo", repo, "pr", pr.Number, "err", err)
				continue
			case !d.Open:
				continue
			default:
				dec = trail.Route(TrailPR(d, false), viewer.Login)
			}
			t, issue, ok := ticketOf(pr, d, viewer.Login, repo)
			switch dec.Action {
			case trail.ActNeedsHuman:
				sum.NeedsHuman++
				s.say("  [needs-human] %s#%d: %s", repo, pr.Number, oneLine(dec.Reason))
				s.event(ctx, "pr.needs-human", sweepID, repo+"#"+strconv.Itoa(pr.Number), dec.Reason)
				continue
			case trail.ActWait:
				sum.Waiting++
				continue
			case trail.ActReviewer, trail.ActImplementation:
			default:
				continue
			}
			if !ok {
				sum.Failed++
				s.say("  [skip] %s#%d: cannot tell which Ticket it implements", repo, pr.Number)
				continue
			}
			is, err := gh.Issue(ctx, repo, issue)
			if err != nil || !is.Open {
				sum.Failed++
				s.say("  [skip] %s: the Ticket cannot be read or is closed", t.Key)
				continue
			}
			t.Title, t.Body = is.Title, is.Body

			var stop bool
			if dec.Action == trail.ActReviewer {
				ran, st := s.runReview(ctx, sweepID, rev, repo, pr, d, dec, t)
				stop = st
				if ran {
					sum.Reviews++
					started++
				} else if !st {
					sum.Refused++
				}
			} else {
				ran, st := s.runRevision(ctx, sweepID, impl, repo, pr, d, dec, t, viewer.Login)
				stop = st
				if ran {
					sum.Revisions++
					started++
				} else if !st {
					sum.Refused++
				}
			}
			if stop {
				s.say("  Not starting more Runs this Sweep.")
				return sum
			}
		}
	}
	return sum
}

func (s *Sweep) event(ctx context.Context, kind, sweepID, ticket, msg string) {
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.Hub.Event(ectx, api.EventRequest{Kind: kind, SweepID: sweepID, Ticket: ticket, Message: oneLine(msg)})
}

func (s *Sweep) runReview(ctx context.Context, sweepID string, rev *Reviewer, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket) (ran, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, AgentReviewer, rev.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := rev.Review(rctx, ReviewJob{
			Repo: repo, Base: pr.BaseRef, Branch: pr.HeadRef, PR: pr.Number, HeadSHA: d.HeadSHA,
			Round: max(dec.Round, 1), Ticket: t, RunID: runID,
		})
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		switch res.Outcome {
		case Reviewed:
			return res.Run.Finish(), "verdict " + res.Verdict, nil
		case Stale:
			f := res.Run.Finish()
			f.Status, f.Error = api.RunCancelled, res.Detail
			return f, "stale", nil
		default:
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
	})
}

func (s *Sweep) runRevision(ctx context.Context, sweepID string, impl *Implementer, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, self string) (ran, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, AgentImplementation, impl.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := impl.Implement(rctx, ImplementJob{
			Repo: repo, Base: pr.BaseRef, Ticket: t, Branch: pr.HeadRef, PR: pr.Number,
			Round: max(dec.Round, 1), Feedback: feedbackFor(d, self, ciFrom(d.Checks)), RunID: runID,
		})
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		switch res.Outcome {
		case Pushed, NoChanges:
			return res.Run.Finish(), string(res.Outcome), nil
		default:
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
	})
}

// failWith builds a failed finish request, keeping usage if the Agent ran.
func failWith(r platform.RunResult, err error) api.RunFinishRequest {
	f := api.RunFinishRequest{Status: api.RunFailed}
	if r.Status != "" {
		f = r.Finish()
		f.Status = api.RunFailed
	}
	f.Error = oneLine(err.Error())
	return f
}

// withRun takes a Run lease from the Hub, keeps it alive while do works, and
// records the outcome. ran is false when the Hub refused; stop is true when
// the refusal means no more Runs should start this Sweep.
func (s *Sweep) withRun(ctx context.Context, sweepID, ticket, repo, agent, model string,
	do func(ctx context.Context, runID string) (api.RunFinishRequest, string, error)) (ran, stop bool) {

	start, err := s.Hub.StartRun(ctx, api.RunStartRequest{SweepID: sweepID, Ticket: ticket, Repo: repo, Agent: agent, Platform: "claude", Model: model})
	if err != nil {
		var he *HubError
		if errors.As(err, &he) && he.Body.Error == api.ErrRefused {
			s.say("  [refused] %s %s: %s", agent, ticket, oneLine(he.Body.Reason+": "+he.Body.Detail))
			switch he.Body.Reason {
			case api.ReasonBudgetExhausted, api.ReasonConcurrency, api.ReasonSweepNotActive, api.ReasonAgentDisabled:
				return false, true
			}
			return false, false
		}
		s.Log.Warn("start run", "err", err)
		s.say("  [skip] %s %s: could not start a Run: %s", agent, ticket, oneLine(err.Error()))
		return false, IsHubCode(err, api.ErrPaused) || IsHubCode(err, api.ErrSweepActive)
	}
	s.say("  [run] %s on %s (%s)", agent, ticket, start.ID)

	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go s.runHeartbeat(rctx, start.ID, time.Duration(start.HeartbeatIntervalSeconds)*time.Second, cancel)

	fin, note, derr := do(rctx, start.ID)
	cancel()
	if derr != nil {
		s.Log.Warn("run", "agent", agent, "run", start.ID, "err", derr)
	}
	if ctx.Err() != nil {
		fin.Status, fin.Error = api.RunCancelled, "the Sweep was interrupted"
	}
	if fin.Status == "" {
		fin.Status, fin.Error = api.RunFailed, "the Run produced no result"
	}
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer fcancel()
	if err := s.Hub.FinishRun(fctx, start.ID, fin); err != nil {
		s.Log.Warn("finish run", "run", start.ID, "err", err)
	}
	msg := fin.Status
	if note != "" {
		msg += " (" + note + ")"
	}
	if fin.Error != "" {
		msg += ": " + oneLine(fin.Error)
	}
	s.say("  [%s] %s on %s: %s", fin.Status, agent, ticket, msg)
	return true, false
}

func (s *Sweep) runHeartbeat(ctx context.Context, runID string, every time.Duration, stop context.CancelFunc) {
	if every <= 0 {
		every = api.HeartbeatInterval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Hub.RunHeartbeat(ctx, runID); err != nil {
				s.Log.Warn("run heartbeat", "err", err)
				if IsHubCode(err, api.ErrConflict) || IsHubCode(err, api.ErrNotFound) {
					stop() // the lease is gone; stop the Agent
					return
				}
			}
		}
	}
}
