package runner

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// ticketRef is the "owner/name#number" a Board card stands for.
func ticketRef(it github.Item) string { return it.Repo + "#" + strconv.Itoa(it.Number) }

// candidatesFrom reduces the Board to what dispatch decisions need. Cards that
// are not open issues of an active repo, or sit in a column no Stage maps to,
// are left out: the squad ignores them (decision 23).
func candidatesFrom(items []github.Item, columns map[string]string, stacks map[string]string, active []string) []dispatch.Candidate {
	stageOf := map[string]string{}
	for st, col := range columns {
		stageOf[col] = st
	}
	isActive := map[string]bool{}
	for _, r := range active {
		isActive[r] = true
	}
	var out []dispatch.Candidate
	for _, it := range items {
		stage, ok := stageOf[it.Status]
		if it.Type != "ISSUE" || !strings.EqualFold(it.State, "OPEN") || !ok || !isActive[it.Repo] {
			continue
		}
		out = append(out, dispatch.Candidate{
			Ref: ticketRef(it), Stage: stage, Role: it.Role, Stack: stacks[it.Repo],
			NeedsHuman: stage == "Needs Human", Blockers: it.BlockedBy,
		})
	}
	return out
}

// obviousPlan is the deterministic part of triage (ADR 0004): every Ticket
// that exactly one Agent may act on gets an entry. Which Agents exist is the
// Hub's business and is checked by Validate, not here.
func obviousPlan(cands []dispatch.Candidate) dispatch.Plan {
	var p dispatch.Plan
	for _, c := range cands {
		if a := c.Allowed(); len(a) == 1 {
			p.Entries = append(p.Entries, dispatch.Entry{Agent: a[0], Ticket: c.Ref, Reason: "routed by Stage " + c.Stage})
		}
	}
	return p
}

// dispatchTickets starts Agents on Tickets that are ready for them. Today
// that is Implementation on a Ready card; the PM, Product Owner and Architect
// join as their Runs are built. Whatever the plan says is validated against
// the Board first, and the Hub still decides whether each Run may start.
func (s *Sweep) dispatchTickets(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, items []github.Item, active []string, started *int, sum *WorkSummary) {
	stacks := map[string]string{}
	for _, r := range cfg.Repos {
		stacks[r.FullName] = r.Stack
	}
	cands := candidatesFrom(items, cfg.Board.Columns, stacks, active)
	threads := s.readThreads(ctx, gh, cands) // marks Tickets waiting for a human reply
	plan := obviousPlan(cands)
	accepted, rejected := dispatch.Validate(plan, dispatch.World{Candidates: cands, Enabled: cfg.EnabledAgents, ActiveRepos: active})
	for _, r := range rejected {
		// Ref and reason are checked values, not Ticket text.
		s.say("  [not dispatched] %s: %s", r.Entry.Ticket, r.Reason)
	}
	itemID := map[string]string{}
	for _, it := range items {
		itemID[ticketRef(it)] = it.ID
	}
	openBranches := map[string]map[string]bool{} // repo -> head branches of open PRs
	max := s.maxRuns()
	for _, e := range accepted {
		if ctx.Err() != nil || *started >= max {
			return
		}
		if e.Agent == dispatch.AgentPM {
			s.dispatchPM(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], active, started, sum)
			continue
		}
		switch e.Agent {
		case dispatch.AgentPO:
			s.dispatchPO(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], threads[e.Ticket], started, sum)
			continue
		case dispatch.AgentArchitect:
			s.dispatchArchitect(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], threads[e.Ticket], started, sum)
			continue
		}
		if !strings.HasPrefix(e.Agent, dispatch.ImplementationPrefix) {
			continue
		}
		repo := dispatch.RepoOf(e.Ticket)
		impl, _, err := s.Workers.For(repo, stacks[repo], gh)
		if err != nil {
			s.say("  [skip] %s: %s", e.Ticket, oneLine(err.Error()))
			continue
		}
		if openBranches[repo] == nil {
			prs, _, err := gh.OpenPRs(ctx, repo)
			if err != nil {
				s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
				continue
			}
			openBranches[repo] = map[string]bool{}
			for _, pr := range prs {
				openBranches[repo][pr.HeadRef] = true
			}
		}
		// A Ticket that already has a squad PR is the PR's business (review and
		// revision), not a new Implementation Run.
		if openBranches[repo][BranchFor(e.Ticket)] {
			continue
		}
		n, _ := strconv.Atoi(e.Ticket[strings.LastIndex(e.Ticket, "#")+1:])
		is, err := gh.Issue(ctx, repo, n)
		if err != nil || !is.Open {
			sum.Failed++
			s.say("  [skip] %s: the Ticket cannot be read or is closed", e.Ticket)
			continue
		}
		info, err := gh.Repo(ctx, repo)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		t := Ticket{Key: e.Ticket, Title: is.Title, Body: is.Body}
		status, stop, res := s.runFirst(ctx, sweepID, impl, e.Agent, repo, info.DefaultBranch, t)
		switch status {
		case "":
			if !stop {
				sum.Refused++
			}
		case api.RunSucceeded:
			*started++
			sum.Dispatched++
			if res.Outcome == Pushed {
				s.moveCard(ctx, gh, board, cfg, itemID[e.Ticket], "In Review")
			}
		case api.RunCancelled:
			*started++
			sum.Cancelled++
		default:
			*started++
			sum.Failed++
		}
		if stop {
			s.say("  Not starting more Runs this Sweep.")
			return
		}
	}
}

// runFirst is the first Implementation Run on a Ticket: no PR exists yet, so
// the Runner opens one if the Agent changed anything.
func (s *Sweep) runFirst(ctx context.Context, sweepID string, impl *Implementer, agent, repo, base string, t Ticket) (status string, stop bool, res ImplementResult) {
	status, stop = s.withRun(ctx, sweepID, t.Key, repo, agent, impl.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		var err error
		res, err = impl.Implement(rctx, ImplementJob{
			Repo: repo, Base: base, Ticket: t, Branch: BranchFor(t.Key), Round: 1, RunID: runID,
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
	return status, stop, res
}

// moveCard moves a card to the column a Stage maps to. A failure is logged and
// not fatal: the PR exists, and the next Sweep sees the card still in Ready,
// finds the PR, and leaves it to PR routing.
func (s *Sweep) moveCard(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, itemID, stage string) {
	col := cfg.Board.Columns[stage]
	if itemID == "" || col == "" {
		return
	}
	if err := gh.MoveItem(ctx, *board, itemID, col); err != nil {
		s.Log.Warn("move card", "stage", stage, "err", err)
		s.say("  [warn] could not move the card to %s", stage)
	}
}

// dispatchPM runs the PM on one To Do Ticket and counts the result.
func (s *Sweep) dispatchPM(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, active []string, started *int, sum *WorkSummary) {
	if s.Workers.PM == nil {
		return
	}
	repo := dispatch.RepoOf(e.Ticket)
	n, _ := strconv.Atoi(e.Ticket[strings.LastIndex(e.Ticket, "#")+1:])
	is, err := gh.Issue(ctx, repo, n)
	if err != nil || !is.Open {
		sum.Failed++
		s.say("  [skip] %s: the Ticket cannot be read or is closed", e.Ticket)
		return
	}
	pm := s.Workers.PM(gh)
	job := CardJob{
		Ticket: Ticket{Key: e.Ticket, Title: is.Title, Body: is.Body},
		Repos:  active, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID,
	}
	var res CardResult
	status, stop := s.withRun(ctx, sweepID, e.Ticket, repo, dispatch.AgentPM, pm.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		job.RunID = runID
		var err error
		res, err = pm.Card(rctx, job)
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		if res.Outcome != Carded {
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
		return res.Run.Finish(), res.Decision, nil
	})
	switch status {
	case "":
		if !stop {
			sum.Refused++
		}
	case api.RunSucceeded:
		*started++
		sum.Dispatched++
	case api.RunCancelled:
		*started++
		sum.Cancelled++
	default:
		*started++
		sum.Failed++
	}
	if stop {
		s.say("  Not starting more Runs this Sweep.")
		*started = s.maxRuns() // no further Runs this Sweep
	}
}
