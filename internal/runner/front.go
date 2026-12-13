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

// ticketKnown reports whether key is in set. The repo's letter case is not
// part of a Ticket's identity: GitHub's name and the name stored in config
// or in a pull request can differ by case and still be the same Ticket.
func ticketKnown(set map[string]bool, key string) bool {
	if set[key] {
		return true
	}
	for k := range set {
		if strings.EqualFold(k, key) {
			return true
		}
	}
	return false
}

// configuredRepo is the repo as config spells it, and that repo's stack.
// A Board card can spell the same repo with different letter case. An unknown
// repo comes back as itself, with an empty stack.
func configuredRepo(repos []api.RepoRef, repo string) (name, stack string) {
	for _, r := range repos {
		if strings.EqualFold(r.FullName, repo) {
			return r.FullName, r.Stack
		}
	}
	return repo, ""
}

// needsHumanCard is an issue whose status is the Needs Human column.
// open is whether that issue is still open. A closed one still closes the
// failure streak, and it does not stop work on an open pull request.
type needsHumanCard struct {
	ref  string
	open bool
}

// needsHumanRefs lists issue cards sitting in Needs Human. The column is the
// one config maps to that stage, so another stage mapped onto the same name
// cannot hide it. The fetch summary counts every card in that column,
// including a closed issue and a repo that is not active. Those still close
// the failure streak. Pull requests and drafts are left out; they are not
// the Ticket key the retry cap counts.
func needsHumanRefs(items []github.Item, columns map[string]string) []needsHumanCard {
	col := columns["Needs Human"]
	if col == "" {
		return nil
	}
	var out []needsHumanCard
	seen := map[string]bool{}
	for _, it := range items {
		if !strings.EqualFold(it.Type, "ISSUE") || it.Repo == "" || it.Number <= 0 || it.Status != col {
			continue
		}
		ref := ticketRef(it)
		if seen[strings.ToLower(ref)] {
			continue
		}
		seen[strings.ToLower(ref)] = true
		out = append(out, needsHumanCard{ref: ref, open: strings.EqualFold(it.State, "OPEN")})
	}
	return out
}

// candidatesFrom reduces the Board to what dispatch decisions need. Cards that
// are not open issues of an active repo, or sit in a column no Stage maps to,
// are left out: the squad ignores them (decision 23).
func candidatesFrom(items []github.Item, columns map[string]string, stacks map[string]string, active []string) []dispatch.Candidate {
	stageOf := map[string]string{}
	for st, col := range columns {
		stageOf[col] = st
	}
	activeFold := map[string]string{}
	for _, r := range active {
		activeFold[strings.ToLower(r)] = r
	}
	stackFold := map[string]string{}
	for name, stack := range stacks {
		stackFold[strings.ToLower(name)] = stack
	}
	var out []dispatch.Candidate
	for _, it := range items {
		stage, ok := stageOf[it.Status]
		if _, active := activeFold[strings.ToLower(it.Repo)]; it.Type != "ISSUE" || !strings.EqualFold(it.State, "OPEN") || !ok || !active {
			continue
		}
		out = append(out, dispatch.Candidate{
			Ref: ticketRef(it), Stage: stage, Role: it.Role, Stack: stackFold[strings.ToLower(it.Repo)],
			NeedsHuman: stage == "Needs Human", Blockers: it.BlockedBy,
		})
	}
	return out
}

// planNeedsRole reports whether any accepted entry writes the Role field.
func planNeedsRole(entries []dispatch.Entry) bool {
	for _, e := range entries {
		switch e.Agent {
		case dispatch.AgentPM, dispatch.AgentPO, dispatch.AgentArchitect:
			return true
		}
	}
	return false
}

// obviousPlan is the deterministic part of triage (ADR 0004): every Ticket
// that exactly one Agent may act on gets an entry. Which Agents exist is the
// Hub's business and is checked by Validate, not here.
func obviousPlan(cands []dispatch.Candidate) dispatch.Plan {
	var p dispatch.Plan
	for _, c := range cands {
		if a := c.Allowed(); len(a) == 1 {
			reason := "routed by Stage " + c.Stage
			if c.ResumePM {
				reason = "its children are in Done"
			}
			p.Entries = append(p.Entries, dispatch.Entry{Agent: a[0], Ticket: c.Ref, Reason: reason})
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
	// Tickets already in Needs Human are announced to the Hub every Sweep by
	// work, ahead of any Run, so that this function being skipped does not
	// drop them from the Hub's page.
	self := s.selfLogin(ctx, gh)
	if self == "" {
		s.say("  [skip] Tickets: the Runner's GitHub login is unknown, so no Ticket's author can be checked")
		return
	}
	cands := s.authoredByTheTrusted(candidatesFrom(items, cfg.Board.Columns, stacks, active), items, self)
	resume := parentsReady(items, cfg.Board.Columns)
	for i := range cands {
		if resume[strings.ToLower(cands[i].Ref)] && (cands[i].Stage == dispatch.StageInProgress || cands[i].Stage == dispatch.StagePlanned) {
			cands[i].ResumePM = true
		}
	}
	s.readThreads(ctx, gh, cands, *started) // marks Tickets waiting for a human reply
	plan := obviousPlan(cands)
	accepted, rejected := dispatch.Validate(plan, dispatch.World{Candidates: cands, Enabled: cfg.EnabledAgents, ActiveRepos: active})
	for _, r := range rejected {
		// Ref and reason are checked values, not Ticket text.
		s.say("  [not dispatched] %s: %s", r.Entry.Ticket, r.Reason)
	}
	// One read of the Board is shared by every card. Create Role once and
	// keep the id, so the second PM card does not try to create it again.
	if planNeedsRole(accepted) {
		updated, err := gh.EnsureRoleField(ctx, *board)
		if err != nil {
			s.say("  [warn] Role field: %s", oneLine(err.Error()))
		} else {
			*board = updated
		}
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
		switch {
		case e.Agent == dispatch.AgentPM:
			s.dispatchPM(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], active, started, sum)
			continue
		case e.Agent == dispatch.AgentPO:
			s.dispatchPO(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], started, sum)
			continue
		case e.Agent == dispatch.AgentArchitect:
			s.dispatchArchitect(ctx, sweepID, gh, board, cfg, e, itemID[e.Ticket], started, sum)
			continue
		case !strings.HasPrefix(e.Agent, dispatch.ImplementationPrefix):
			continue
		}
		repo, stack := configuredRepo(cfg.Repos, dispatch.RepoOf(e.Ticket))
		impl, _, err := s.Workers.For(repo, stack, gh)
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
		ft, ok := s.freshTicket(ctx, gh, board, cfg, e, itemID[e.Ticket], sum)
		if !ok {
			continue
		}
		info, err := gh.Repo(ctx, repo)
		if err != nil {
			s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
			continue
		}
		status, stop, res := s.runFirst(ctx, sweepID, impl, e.Agent, repo, info.DefaultBranch, ft.Ticket, ft.Thread)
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

// authoredByTheTrusted drops the Tickets whose issue was opened by someone who
// is not authorised (the Runner's own login, or OWNER, MEMBER or COLLABORATOR).
// Such a Ticket gets no PM, PO, Architect or Implementation Run, ever, and no
// comment changes that. The author rides on the Board read (github.Item), so
// refusing one costs no request. Cards already in Needs Human are not
// dispatched anyway and are kept here so that nothing else changes for them.
func (s *Sweep) authoredByTheTrusted(cands []dispatch.Candidate, items []github.Item, self string) []dispatch.Candidate {
	trusted := map[string]bool{}
	for _, it := range items {
		trusted[ticketRef(it)] = it.AuthorTrusted(self)
	}
	out := cands[:0:0]
	for _, c := range cands {
		if !trusted[c.Ref] {
			if len(c.Allowed()) == 1 {
				s.say("  [not dispatched] %s: the author is not trusted", c.Ref)
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

// runFirst is the first Implementation Run on a Ticket: no PR exists yet, so
// the Runner opens one if the Agent changed anything.
func (s *Sweep) runFirst(ctx context.Context, sweepID string, impl *Implementer, agent, repo, base string, t Ticket, thread []ThreadComment) (status string, stop bool, res ImplementResult) {
	status, stop = s.withRun(ctx, sweepID, t.Key, repo, agent, modelOf(impl.Claude, impl.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		var err error
		res, err = impl.Implement(rctx, ImplementJob{
			Repo: repo, Base: base, Ticket: t, Branch: BranchFor(t.Key), Round: 1, RunID: runID, Thread: thread,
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
func (s *Sweep) moveCard(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, itemID, stage string) bool {
	if cfg.Board == nil || itemID == "" {
		return false
	}
	col := cfg.Board.Columns[stage]
	if col == "" {
		return false
	}
	if err := gh.MoveItem(ctx, *board, itemID, col); err != nil {
		s.Log.Warn("move card", "stage", stage, "err", err)
		s.say("  [warn] could not move the card to %s", stage)
		return false
	}
	return true
}

// dispatchPM runs the PM on one To Do Ticket and counts the result.
func (s *Sweep) dispatchPM(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, active []string, started *int, sum *WorkSummary) {
	if s.Workers.PM == nil {
		return
	}
	repo := dispatch.RepoOf(e.Ticket)
	ft, ok := s.freshTicket(ctx, gh, board, cfg, e, itemID, sum)
	if !ok {
		return
	}
	pm := s.Workers.PM(gh)
	job := CardJob{
		Ticket: ft.Ticket, Thread: ft.Thread,
		Repos: active, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID,
		// A child asked for the Architect would sit unserved without one.
		ArchitectEnabled: s.architectOn(cfg),
	}
	var res CardResult
	status, stop := s.withRun(ctx, sweepID, e.Ticket, repo, dispatch.AgentPM, modelOf(pm.Claude, pm.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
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
	// A failed Card Run leaves To Do. The retry cap does not apply to the PM,
	// so the Board is what stops the next Sweep: Needs Human, with the error
	// and the end of the transcript on the Ticket. A cancelled Sweep does
	// not: the card stays in To Do and is read again. A run that already
	// moved the card still gets the failure comment, so a split that reached
	// Needs Human without its own comment is not silent.
	if status == api.RunFailed {
		if s.handoffFailedPM(ctx, gh, board, cfg, e.Ticket, itemID, job.RunID, res) {
			res.NeedsHuman = true
		}
	}
	s.ticketNeedsHuman(ctx, sweepID, e.Ticket, res.NeedsHuman)
	s.count(status, stop, started, sum)
}
