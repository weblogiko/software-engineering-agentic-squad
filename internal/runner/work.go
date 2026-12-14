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
	// Platform is the name recorded on each Run ("claude" or "grok").
	Platform string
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
// anything a human said). Untrusted text; it goes into a fence. The Architect's
// gate entries are left out: what the gate accepted reaches the prompt in a
// section of its own, built from the Runner's own record (acceptedByGate), so
// that no label inside this text decides what is authoritative.
func feedbackFor(d github.PRDetail, self string, ci trail.CI) string {
	var b strings.Builder
	if ci == trail.CIFailed {
		b.WriteString("CI is failing on the current head of the branch. Find out why and fix it.\n\n")
	}
	b.WriteString(entriesFor(d, self, false))
	return b.String()
}

// requestFor is what the Architect's gate judges: the comments since the last
// push, with the Architect's own earlier gate entries kept (labelled as
// decisions already taken) because a human reply to a "no go" is a request to
// look again.
func requestFor(d github.PRDetail, self string) string { return entriesFor(d, self, true) }

func entriesFor(d github.PRDetail, self string, withGates bool) string {
	var entries []string
	for _, c := range d.Comments[lastPushIndex(d, self):] {
		who := c.Author
		if strings.EqualFold(who, self) {
			if h, ok := trail.Parse(c.Body); ok {
				who = "the " + h.Agent + " (round " + strconv.Itoa(h.Round) + ")"
				if h.Kind == trail.KindGate {
					if !withGates {
						continue
					}
					who = "the architect's earlier gate decision (round " + strconv.Itoa(h.Round) + ", " + h.Verdict + ")"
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
		return last[:cut] + "\n[truncated]"
	}
	var b strings.Builder
	if kept < len(entries) {
		b.WriteString("[earlier comments were left out]\n\n")
	}
	for _, e := range entries[len(entries)-kept:] {
		b.WriteString(e)
	}
	return b.String()
}

// newestAt is the time of the newest comment of the trail, the point a Run
// routed on it has read up to.
func newestAt(d github.PRDetail) time.Time {
	if len(d.Comments) == 0 {
		return time.Time{}
	}
	return d.Comments[len(d.Comments)-1].At
}

// ticketThread reads a Ticket's trusted conversation for a PR Run. The
// acceptance criteria a human approved live there, not in the issue body, and
// the Reviewer, the Architect and a revision all need them.
func (s *Sweep) ticketThread(ctx context.Context, gh *github.Client, repo string, issue int, self string) ([]ThreadComment, bool) {
	cs, err := gh.IssueComments(ctx, repo, issue, self)
	if err != nil {
		return nil, false
	}
	return trustedThread(cs, self), true
}

// work looks at every open squad PR of the active repos and does what routing
// says: review it, revise it, or leave it to a human. It stops starting Runs
// when the Hub says the Sweep has used its budget or Run allowance.
//
// Reviewer change requests and human comments go to the Architect for a
// go/no-go before the Implementation Agent acts (decision 30), but only when
// the Architect is enabled in the Hub config and the Runner can build one.
// Otherwise they go straight to Implementation, as before the gate existed.
func (s *Sweep) workPRs(ctx context.Context, sweepID string, gh *github.Client, active []string, repos []api.RepoRef, enabledAgents []string, needsHuman map[string]bool) (sum WorkSummary, started int, stopped bool) {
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
	halted := false // the Hub said to start no more Runs this Sweep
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
			if ctx.Err() != nil {
				return sum, started, true
			}
			if !strings.HasPrefix(pr.HeadRef, "squad/") || !strings.EqualFold(pr.Author, viewer.Login) {
				continue
			}
			sum.Looked++
			// The trail holds only the Runner's and trusted humans' comments
			// (github.PRDetail), so nothing below can be steered by a stranger.
			d, err := gh.PRDetail(ctx, repo, pr.Number, viewer.Login)
			if err != nil {
				sum.Failed++
				s.Log.Warn("read PR", "repo", repo, "pr", pr.Number, "err", err)
				continue
			}
			if !d.Open {
				continue
			}
			t, issue, ok := ticketOf(pr, d, viewer.Login, repo)
			// A card a human put in Needs Human stops the squad's work on its PR
			// too (CONTEXT.md: Agents ignore it until a human removes it).
			dec := trail.Route(TrailPR(d, ok && ticketKnown(needsHuman, t.Key)), viewer.Login, routeOpts...)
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
				// The only three actions that fall through to start a Run.
			default:
				continue
			}
			if started >= max || halted {
				// No Run may start, but the loop goes on so that PRs that need a
				// human are still announced to the Hub (the case above) and the
				// Needs Human page does not lose them for lack of allowance.
				stopped = true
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
			if !is.AuthorTrusted(viewer.Login) {
				// A Ticket opened by a stranger gets no Agent, ever, including on a
				// PR that already exists for it.
				s.say("  [not dispatched] %s: the author is not trusted", t.Key)
				continue
			}
			thread, ok := s.ticketThread(ctx, gh, repo, issue, viewer.Login)
			if !ok {
				sum.Failed++
				s.say("  [skip] %s: its comments cannot be read", t.Key)
				continue
			}
			t.Title, t.Body = is.Title, is.Body

			var status string
			var stop bool
			var onSuccess *int
			switch dec.Action {
			case trail.ActReviewer:
				status, stop = s.runReview(ctx, sweepID, rev, repo, pr, d, dec, t, thread, viewer.Login)
				onSuccess = &sum.Reviews
			case trail.ActArchitect:
				arch, err := w.Architect(repo, gh)
				if err != nil {
					sum.Failed++
					s.say("  [skip] %s#%d: %s", repo, pr.Number, oneLine(err.Error()))
					continue
				}
				status, stop = s.runGate(ctx, sweepID, arch, repo, pr, d, dec, t, thread, viewer.Login)
				onSuccess = &sum.Gates
			default:
				agent := implementationAgent(stack[repo])
				if agent == "" {
					sum.Refused++
					s.say("  [skip] %s#%d: no Implementation Agent for the %q stack yet", repo, pr.Number, stack[repo])
					continue
				}
				status, stop = s.runRevision(ctx, sweepID, impl, agent, repo, pr, d, dec, t, thread, viewer.Login)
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
				halted = true
			}
		}
	}
	return sum, started, stopped || halted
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
func (s *Sweep) work(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, items []github.Item, active []string, boardTruncated bool) WorkSummary {
	// The Board as read at the start of the Sweep stands until a Run starts.
	// boardTruncated is the Board page only, not the open-PR page: a parent
	// is handed back only when every child card was in that read.
	id := ""
	if board != nil {
		id = board.ID
	}
	s.snap, s.freshReads = boardSnapshot{boardID: id, items: items, ok: true, truncated: boardTruncated}, 0
	s.workGH, s.workBoard, s.workCfg, s.handed = gh, board, cfg, map[string]bool{}
	defer func() {
		s.workGH, s.workBoard, s.handed = nil, nil, nil
		s.workCfg = api.ConfigBody{}
	}()
	// Tickets in Needs Human are announced to the Hub first, whatever else the
	// Sweep does: the Hub's page lists a Ticket only while it keeps being
	// announced, and a Sweep that spends its allowance on PR Runs must not make
	// every such Ticket drop off it.
	needsHuman := s.noteNeedsHuman(ctx, sweepID, cfg, items, active)
	// In Review cards whose pull requests are all merged move to Done before
	// anyone is dispatched, so a parent parked in In Progress sees those
	// children as Done in this same Sweep.
	s.advanceProject(ctx, gh, board, cfg, items, active)
	sum, started, stopped := s.workPRs(ctx, sweepID, gh, active, cfg.Repos, cfg.EnabledAgents, needsHuman)
	if !stopped {
		s.dispatchTickets(ctx, sweepID, gh, board, cfg, items, active, &started, &sum)
	}
	return sum
}

// noteNeedsHuman tells the Hub about every issue card already in Needs Human.
// That report closes the Ticket's failure streak, so a Sweep that fetched the
// Board and launches no Agent still posts it. A closed issue is reported, and
// so is a repo that is not active. The returned set is only the open issues:
// that is what stops work on an open pull request. A closed issue does not.
func (s *Sweep) noteNeedsHuman(ctx context.Context, sweepID string, cfg api.ConfigBody, items []github.Item, _ []string) map[string]bool {
	columns := map[string]string{}
	if cfg.Board != nil {
		columns = cfg.Board.Columns
	}
	return s.reportNeedsHuman(ctx, sweepID, []sweepBoard{{ref: api.BoardRef{Columns: columns}, items: items}})
}

func (s *Sweep) reportNeedsHuman(ctx context.Context, sweepID string, boards []sweepBoard) map[string]bool {
	needsHuman := map[string]bool{}
	type card struct {
		ref  string
		open bool
	}
	var list []card
	seen := map[string]int{}
	for _, b := range boards {
		for _, c := range needsHumanRefs(b.items, b.ref.Columns) {
			key := strings.ToLower(c.ref)
			if i, ok := seen[key]; ok {
				if c.open {
					list[i].open = true
				}
				continue
			}
			seen[key] = len(list)
			list = append(list, card{ref: c.ref, open: c.open})
		}
	}
	for _, c := range list {

		// An open card counts as Needs Human for this Sweep either way:
		// Agents leave it alone. The failure streak closes only when the Hub
		// accepts the report. The fetch summary's "Needs Human N" line is
		// only a column count and does not do this.
		if c.open {
			needsHuman[c.ref] = true
		}
		if err := s.event(ctx, EventTicketNeedsHuman, sweepID, c.ref, "the card is in Needs Human"); err != nil {
			if s.Log != nil {
				s.Log.Warn("needs human", "ticket", c.ref, "err", err)
			}
			s.say("  [warn] %s: the Hub did not record that the card is in Needs Human, so its failure streak stays open", c.ref)
			continue
		}
		s.say("  [needs-human] %s: the card is in Needs Human", c.ref)
	}
	return needsHuman
}

func (s *Sweep) event(ctx context.Context, kind, sweepID, ticket, msg string) error {
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.Hub.Event(ectx, api.EventRequest{Kind: kind, SweepID: sweepID, Ticket: ticket, Message: oneLine(msg)})
}

func (s *Sweep) runReview(ctx context.Context, sweepID string, rev *Reviewer, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, thread []ThreadComment, self string) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, AgentReviewer, modelOf(rev.Claude, rev.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := rev.Review(rctx, ReviewJob{
			Repo: repo, Base: pr.BaseRef, Branch: pr.HeadRef, PR: pr.Number, HeadSHA: d.HeadSHA,
			Round:  max(dec.Round, 1), // routing gives round 0 before any trail entry exists
			Ticket: t, Thread: thread, Declined: declinedSince(d, self), Covers: newestAt(d), RunID: runID,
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

func (s *Sweep) runGate(ctx context.Context, sweepID string, arch *Architect, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, thread []ThreadComment, self string) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, dispatch.AgentArchitect, modelOf(arch.Claude, arch.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		res, err := arch.Gate(rctx, GateJob{
			Repo: repo, Base: pr.BaseRef, Branch: pr.HeadRef, PR: pr.Number, HeadSHA: d.HeadSHA,
			Round:   max(dec.Round, 1),
			Request: requestFor(d, self), Thread: thread, Covers: newestAt(d),
			Ticket: t, RunID: runID,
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

func (s *Sweep) runRevision(ctx context.Context, sweepID string, impl *Implementer, agent, repo string, pr github.PR, d github.PRDetail, dec trail.Decision, t Ticket, thread []ThreadComment, self string) (status string, stop bool) {
	return s.withRun(ctx, sweepID, t.Key, repo, agent, modelOf(impl.Claude, impl.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		accepted, _ := acceptedByGate(d, self)
		res, err := impl.Implement(rctx, ImplementJob{
			Repo: repo, Base: pr.BaseRef, Ticket: t, Branch: pr.HeadRef, PR: pr.Number,
			Round: max(dec.Round, 1), Feedback: feedbackFor(d, self, ciFrom(d.Checks)), Thread: thread, Accepted: accepted, RunID: runID,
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

	platformName := "claude"
	if s.Workers != nil && s.Workers.Platform != "" {
		platformName = s.Workers.Platform
	}
	if ticketKnown(s.handed, ticket) {
		// This Sweep already handed the Ticket to a human. Asking again would
		// succeed: that hand-off closed the failure streak. The repo's letter
		// case is not a different Ticket.
		s.say("  [skip] %s %s: this Sweep already handed it to a human", agent, ticket)
		return "", false
	}
	start, err := s.Hub.StartRun(ctx, api.RunStartRequest{SweepID: sweepID, Ticket: ticket, Repo: repo, Agent: agent, Platform: platformName, Model: model})
	if err != nil {
		var he *HubError
		if errors.As(err, &he) && he.Body.Error == api.ErrRefused {
			s.say("  [refused] %s %s: %s", agent, ticket, oneLine(he.Body.Reason+": "+he.Body.Detail))
			if he.Body.Reason == api.ReasonRetryCap {
				s.handoffRetryCap(ctx, sweepID, ticket, agent, he.Body.Detail)
			}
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
	s.snap.ok = false // a Run can move cards: the Board must be read again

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
