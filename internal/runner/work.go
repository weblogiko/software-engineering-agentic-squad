package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

// AgentReviewer is the Reviewer's name in the Hub's enabled_agents list and
// the Run Ledger. For now one Reviewer serves every Stack; per-Stack Reviewers
// (CONTEXT.md) come when a second Stack needs different review instructions.
const AgentReviewer = "reviewer"

// implementationAgent is the Run Ledger name of a Stack's Implementation
// Agent, or "" when that Stack has none yet.
func implementationAgent(stack string) string {
	if stack == "go" {
		return "implementation-go"
	}
	return ""
}

// DefaultMaxRuns bounds how many Agent Runs one Sweep starts.
const DefaultMaxRuns = 3

// Workers builds the Agents for a repo. A Sweep with no Workers only reads.
type Workers struct {
	For func(repo, stack string, gh *github.Client) (*Implementer, *Reviewer, error)
	// PM builds the PM, which is not tied to a repo. Nil leaves To Do cards alone.
	PM func(gh *github.Client) *PM
	// PO builds the Product Owner, which is not tied to a repo. Nil leaves
	// Refining cards for a PO alone.
	PO func(gh *github.Client) *ProductOwner
	// Architect builds the Architect for a repo's documentation. Nil leaves
	// cards with the Architect Role alone.
	Architect func(repo string, gh *github.Client) (*Architect, error)
	MaxRuns   int
}

// WorkSummary counts what a Sweep did with open squad PRs. Counts only: PR
// text is untrusted and stays out of logs and summaries.
type WorkSummary struct {
	Looked     int `json:"looked"`
	Reviews    int `json:"reviews"`
	Revisions  int `json:"revisions"`
	Gates      int `json:"gates"` // Architect go/no-go answers on change requests
	Waiting    int `json:"waiting"`
	NeedsHuman int `json:"needs_human"`
	Refused    int `json:"refused"`
	Dispatched int `json:"dispatched"` // Tickets on the Board an Agent was started on
	Cancelled  int `json:"cancelled"`  // stale reviews and Runs cut short by an interrupted Sweep or a lost lease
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

// runeStart reports whether b can begin a UTF-8 character (is not a
// continuation byte).
func runeStart(b byte) bool { return b&0xC0 != 0x80 }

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
	var entries []string
	for _, c := range d.Comments[start:] {
		who := c.Author
		if strings.EqualFold(who, self) {
			if h, ok := trail.Parse(c.Body); ok {
				who = "the " + h.Agent + " (round " + strconv.Itoa(h.Round) + ")"
				if h.Kind == trail.KindGate {
					who = "the architect's gate decision (round " + strconv.Itoa(h.Round) + "); its accepted list is authoritative"
				}
			}
		}
		entries = append(entries, fmt.Sprintf("From %s:\n%s\n\n", who, strings.TrimSpace(c.Body)))
	}
	// Over budget, drop the oldest comments first: the latest word of a human
	// matters most. An entry that alone exceeds the budget keeps its start,
	// cut on a character boundary so the prompt stays valid UTF-8.
	kept, size := 0, 0
	for i := len(entries) - 1; i >= 0; i-- {
		if size+len(entries[i]) > maxFeedback {
			break
		}
		size += len(entries[i])
		kept++
	}
	if kept == 0 && len(entries) > 0 {
		last := entries[len(entries)-1]
		cut := maxFeedback
		for cut > 0 && !runeStart(last[cut]) {
			cut--
		}
		b.WriteString(last[:cut] + "\n[truncated]")
		return b.String()
	}
	if kept < len(entries) {
		b.WriteString("[earlier comments were left out]\n\n")
	}
	for _, e := range entries[len(entries)-kept:] {
		b.WriteString(e)
	}
	return b.String()
}

// trustedComments drops comments from authors without write-level standing
// on the repo, except the Runner's own. Anyone with a GitHub account can
// comment on a public repo's PR, and a comment starts a paid Implementation
// Run and reaches the Agent's prompt; fencing that text is not a control
// (ADR 0002), so untrusted comments never reach routing or feedback.
// Returns how many were dropped.
func trustedComments(d *github.PRDetail, self string) (dropped int) {
	kept := d.Comments[:0:0]
	for _, c := range d.Comments {
		if c.Trusted() || strings.EqualFold(c.Author, self) {
			kept = append(kept, c)
		} else {
			dropped++
		}
	}
	d.Comments = kept
	return dropped
}

// work looks at every open squad PR of the active repos and does what routing
// says: review it, revise it, or leave it to a human. It stops starting Runs
// when the Hub says the Sweep has used its budget or Run allowance.
//
// Reviewer change requests and human comments go to the Architect for a
// go/no-go before the Implementation Agent acts (decision 30), but only when
// the Architect is enabled in the Hub config and the Runner can build one.
// Otherwise they go straight to Implementation, as before the gate existed.
func (s *Sweep) workPRs(ctx context.Context, sweepID string, gh *github.Client, active []string, repos []api.RepoRef, enabledAgents []string) (sum WorkSummary, started int, stopped bool) {
	gated := s.Workers.Architect != nil && slices.Contains(enabledAgents, dispatch.AgentArchitect)
	var routeOpts []trail.Option
	if gated {
		routeOpts = append(routeOpts, trail.WithArchitectGate())
	}
	stack := map[string]string{}
	for _, r := range repos {
		stack[r.FullName] = r.Stack
	}
	w := s.Workers
	max := s.maxRuns()
	viewer, err := gh.Viewer(ctx)
	if err != nil {
		s.say("Could not read the Runner's GitHub login; no PRs were worked on.")
		s.Log.Warn("viewer", "err", err)
		return sum, 0, true
	}
	cleared := false
	for _, repo := range active {
		impl, rev, err := w.For(repo, stack[repo], gh)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		if !cleared {
			// The Sweep lock means no other Sweep is running, so anything in the
			// work root is left over from a Sweep that was killed mid-Run.
			clearWorkRoot(impl.WorkRoot, s.Log)
			cleared = true
		}
		prs, more, err := gh.OpenPRs(ctx, repo)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		if more {
			// OpenPRs returns one page. The least recently updated squad PRs
			// are beyond it and are not looked at until the others close.
			s.say("  [warn] %s has more open PRs than one read returns; the oldest were not looked at", repo)
		}
		for _, pr := range prs {
			if ctx.Err() != nil || started >= max {
				return sum, started, true
			}
			if !strings.HasPrefix(pr.HeadRef, "squad/") || !strings.EqualFold(pr.Author, viewer.Login) {
				continue
			}
			sum.Looked++
			d, err := gh.PRDetail(ctx, repo, pr.Number)
			trustedComments(&d, viewer.Login)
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
				dec = trail.Route(TrailPR(d, false), viewer.Login, routeOpts...)
			}
			t, issue, ok := ticketOf(pr, d, viewer.Login, repo)
			switch dec.Action {
			case trail.ActNeedsHuman:
				sum.NeedsHuman++
				s.say("  [needs-human] %s#%d: %s", repo, pr.Number, oneLine(dec.Reason))
				// TODO: this repeats on every Sweep until a human acts. Once Sweeps
				// are scheduled, emit it only when the PR's state changed.
				s.event(ctx, "pr.needs-human", sweepID, repo+"#"+strconv.Itoa(pr.Number), dec.Reason)
				continue
			case trail.ActWait:
				sum.Waiting++
				continue
			case trail.ActReviewer, trail.ActImplementation, trail.ActArchitect:
				// The only two actions that fall through to start a Run.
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

			var status string
			var stop bool
			var onSuccess *int
			switch dec.Action {
			case trail.ActReviewer:
				status, stop = s.runReview(ctx, sweepID, rev, repo, pr, d, dec, t)
				onSuccess = &sum.Reviews
			case trail.ActArchitect:
				arch, err := w.Architect(repo, gh)
				if err != nil {
					sum.Failed++
					s.say("  [skip] %s#%d: %s", repo, pr.Number, oneLine(err.Error()))
					continue
				}
				status, stop = s.runGate(ctx, sweepID, arch, repo, pr, d, dec, t, viewer.Login)
				onSuccess = &sum.Gates
			default:
				agent := implementationAgent(stack[repo])
				if agent == "" {
					sum.Refused++
					s.say("  [skip] %s#%d: no Implementation Agent for the %q stack yet", repo, pr.Number, stack[repo])
					continue
				}
				status, stop = s.runRevision(ctx, sweepID, impl, agent, repo, pr, d, dec, t, viewer.Login)
				onSuccess = &sum.Revisions
			}
			switch status {
			case "": // the Hub refused, or could not be asked
				if !stop {
					sum.Refused++
				}
			case api.RunSucceeded:
				started++
				*onSuccess++
			case api.RunCancelled:
				started++
				sum.Cancelled++
			default:
				started++
				sum.Failed++
			}
			if stop {
				s.say("  Not starting more Runs this Sweep.")
				return sum, started, true
			}
		}
	}
	return sum, started, false
}

// maxRuns is how many Agent Runs one Sweep may start.
func (s *Sweep) maxRuns() int {
	if s.Workers.MaxRuns > 0 {
		return s.Workers.MaxRuns
	}
	return DefaultMaxRuns
}

// work does everything a Sweep does with Agents: first the open squad PRs
// (review, revise or hand to a human), then the Tickets on the Board that are
// ready for an Agent. Both draw on one Run allowance.
func (s *Sweep) work(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, items []github.Item, active []string) WorkSummary {
	sum, started, stopped := s.workPRs(ctx, sweepID, gh, active, cfg.Repos, cfg.EnabledAgents)
	if !stopped {
		s.dispatchTickets(ctx, sweepID, gh, board, cfg, items, active, &started, &sum)
	}
	return sum
}

func (s *Sweep) event(ctx context.Context, kind, sweepID, ticket, msg string) {
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.Hub.Event(ectx, api.EventRequest{Kind: kind, SweepID: sweepID, Ticket: ticket, Message: oneLine(msg)})
}

func (s *Sweep) runReview(ctx context.Context, sweepID string, rev *Reviewer, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, AgentReviewer, rev.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := rev.Review(rctx, ReviewJob{
			Repo: repo, Base: pr.BaseRef, Branch: pr.HeadRef, PR: pr.Number, HeadSHA: d.HeadSHA,
			Round:  max(dec.Round, 1), // routing gives round 0 before any trail entry exists
			Ticket: t, RunID: runID,
		})
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		switch res.Outcome {
		case Reviewed:
			return res.Run.Finish(), "verdict " + res.Verdict, nil
		case Stale:
			// Recorded as cancelled, not failed: the Hub's retry cap counts failed
			// and abandoned Runs only, and a branch that moved is not the Agent's
			// fault.
			f := res.Run.Finish()
			f.Status, f.Error = api.RunCancelled, res.Detail
			return f, "stale", nil
		default:
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
	})
}

func (s *Sweep) runGate(ctx context.Context, sweepID string, arch *Architect, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, self string) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, dispatch.AgentArchitect, arch.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := arch.Gate(rctx, GateJob{
			Repo: repo, Base: pr.BaseRef, Branch: pr.HeadRef, PR: pr.Number, HeadSHA: d.HeadSHA,
			Round:   max(dec.Round, 1),
			Request: feedbackFor(d, self, trail.CINone),
			Ticket:  t, RunID: runID,
		})
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		switch res.Outcome {
		case Gated:
			return res.Run.Finish(), res.Verdict, nil
		case GateStale:
			// Cancelled, not failed, as for a stale review.
			f := res.Run.Finish()
			f.Status, f.Error = api.RunCancelled, res.Detail
			return f, "stale", nil
		default:
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
	})
}

func (s *Sweep) runRevision(ctx context.Context, sweepID string, impl *Implementer, agent, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, self string) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, agent, impl.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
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
// records the outcome in the Run Ledger. status is the status recorded, or ""
// when no Run started; stop is true when no more Runs should start this Sweep
// (the Hub refused for a Sweep-wide reason, or could not be reached).
//
// Two contexts are in play. ctx belongs to the Sweep; rctx belongs to this Run
// and is cancelled when do returns or when the heartbeat finds the lease gone.
// The Run therefore ends in one of three ways, told apart by ctx:
//   - do finished: its own result is recorded;
//   - the Sweep was interrupted (ctx.Err() != nil): recorded cancelled, unless
//     do had already succeeded, since its effects are then on GitHub;
//   - the lease was lost (only rctx is cancelled): do fails, and FinishRun is
//     expected to fail with a conflict because the Hub already marked the Run
//     abandoned. That logged warning is expected, not a bug.
func (s *Sweep) withRun(ctx context.Context, sweepID, ticket, repo, agent, model string,
	do func(ctx context.Context, runID string) (api.RunFinishRequest, string, error)) (status string, stop bool) {

	start, err := s.Hub.StartRun(ctx, api.RunStartRequest{SweepID: sweepID, Ticket: ticket, Repo: repo, Agent: agent, Platform: "claude", Model: model})
	if err != nil {
		var he *HubError
		if errors.As(err, &he) && he.Body.Error == api.ErrRefused {
			s.say("  [refused] %s %s: %s", agent, ticket, oneLine(he.Body.Reason+": "+he.Body.Detail))
			switch he.Body.Reason {
			case api.ReasonBudgetExhausted, api.ReasonConcurrency, api.ReasonSweepNotActive, api.ReasonAgentDisabled, api.ReasonPaused:
				return "", true
			}
			return "", false // this Ticket only (busy, retry cap); try the next PR
		}
		s.Log.Warn("start run", "err", err)
		s.say("  [skip] %s %s: could not start a Run: %s", agent, ticket, oneLine(err.Error()))
		// The Hub is unreachable or unwell: asking again for every PR would only
		// repeat the failure.
		return "", true
	}
	s.say("  [run] %s on %s (%s)", agent, ticket, start.ID)

	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Not joined: a heartbeat in flight when do returns can still race
	// FinishRun below. That is harmless; it gets a conflict and exits.
	go s.runHeartbeat(rctx, start.ID, time.Duration(start.HeartbeatIntervalSeconds)*time.Second, cancel)

	fin, note, derr := do(rctx, start.ID)
	cancel()
	if derr != nil {
		s.Log.Warn("run", "agent", agent, "run", start.ID, "err", derr)
	}
	if ctx.Err() != nil && fin.Status != api.RunSucceeded {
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
	var detail []string
	if note != "" {
		detail = append(detail, note)
	}
	if fin.Error != "" {
		detail = append(detail, oneLine(fin.Error))
	}
	line := fmt.Sprintf("  [%s] %s on %s", fin.Status, agent, ticket)
	if len(detail) > 0 {
		line += ": " + strings.Join(detail, "; ")
	}
	s.say("%s", line)
	return fin.Status, false
}

// clearWorkRoot removes worktree directories a killed Sweep left behind. Git
// forgets their registrations the next time a worktree is added.
func clearWorkRoot(root string, log *slog.Logger) {
	if !filepath.IsAbs(root) || root == "/" {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil && log != nil {
			log.Warn("clear work root", "err", err)
		}
	}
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
