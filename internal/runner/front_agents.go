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

// threadWindow is how many recent comments of a Ticket are read.
const threadWindow = 30

// readThreads reads the conversation of every Ticket in Refining and marks the
// ones waiting for a human reply, so that dispatch leaves them alone. It fails
// closed: a Ticket whose comments cannot be read is marked waiting, because
// running an Agent that cannot see a human's answer, or asking twice, costs
// more than skipping one Sweep. The returned threads hold what may reach an
// Agent's prompt, keyed by Ticket.
func (s *Sweep) readThreads(ctx context.Context, gh *github.Client, cands []dispatch.Candidate) map[string][]ThreadComment {
	threads := map[string][]ThreadComment{}
	if s.Workers.PO == nil && s.Workers.Architect == nil {
		return threads // nobody to dispatch, nothing to read
	}
	self := ""
	selfRead := false
	for i := range cands {
		c := &cands[i]
		if c.Stage != dispatch.StageRefining || c.NeedsHuman {
			continue
		}
		if !selfRead {
			selfRead = true
			v, err := gh.Viewer(ctx)
			if err != nil {
				s.Log.Warn("viewer", "err", err)
			}
			self = v.Login
		}
		repo := dispatch.RepoOf(c.Ref)
		n, _ := strconv.Atoi(c.Ref[strings.LastIndex(c.Ref, "#")+1:])
		cs, err := gh.IssueComments(ctx, repo, n, threadWindow)
		if err != nil || self == "" {
			c.WaitingForReply = true
			s.say("  [skip] %s: its comments cannot be read", c.Ref)
			continue
		}
		c.WaitingForReply = dispatch.WaitingForReply(dispatchComments(cs), self)
		threads[c.Ref] = trustedThread(cs, self)
	}
	return threads
}

// count records how a Run ended in the Sweep's tallies. stop is true when the
// Hub said to start no more Runs.
func (s *Sweep) count(status string, stop bool, started *int, sum *WorkSummary) {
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

// readOpenTicket reads the Ticket an entry names; it must be open.
func (s *Sweep) readOpenTicket(ctx context.Context, gh *github.Client, ref string, sum *WorkSummary) (Ticket, bool) {
	repo := dispatch.RepoOf(ref)
	n, _ := strconv.Atoi(ref[strings.LastIndex(ref, "#")+1:])
	is, err := gh.Issue(ctx, repo, n)
	if err != nil || !is.Open {
		sum.Failed++
		s.say("  [skip] %s: the Ticket cannot be read or is closed", ref)
		return Ticket{}, false
	}
	return Ticket{Key: ref, Title: is.Title, Body: is.Body}, true
}

// dispatchPO runs the Product Owner on one Ticket in Refining.
func (s *Sweep) dispatchPO(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, thread []ThreadComment, started *int, sum *WorkSummary) {
	if s.Workers.PO == nil {
		return
	}
	t, ok := s.readOpenTicket(ctx, gh, e.Ticket, sum)
	if !ok {
		return
	}
	po := s.Workers.PO(gh)
	job := RefineJob{Ticket: t, Comments: thread, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID}
	status, stop := s.withRun(ctx, sweepID, e.Ticket, dispatch.RepoOf(e.Ticket), dispatch.AgentPO, po.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		job.RunID = runID
		res, err := po.Refine(rctx, job)
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		if res.Outcome != Refined {
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
		return res.Run.Finish(), res.Decision, nil
	})
	s.count(status, stop, started, sum)
}

// dispatchArchitect runs the Architect on one Ticket in Refining.
func (s *Sweep) dispatchArchitect(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, thread []ThreadComment, started *int, sum *WorkSummary) {
	if s.Workers.Architect == nil {
		return
	}
	repo := dispatch.RepoOf(e.Ticket)
	arch, err := s.Workers.Architect(repo, gh)
	if err != nil {
		s.say("  [skip] %s: %s", e.Ticket, oneLine(err.Error()))
		return
	}
	t, ok := s.readOpenTicket(ctx, gh, e.Ticket, sum)
	if !ok {
		return
	}
	info, err := gh.Repo(ctx, repo)
	if err != nil {
		s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
		return
	}
	job := ArchitectJob{Repo: repo, Base: info.DefaultBranch, Ticket: t, Comments: thread, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID}
	status, stop := s.withRun(ctx, sweepID, e.Ticket, repo, dispatch.AgentArchitect, arch.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		job.RunID = runID
		res, err := arch.Judge(rctx, job)
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		if res.Outcome != Judged {
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
		return res.Run.Finish(), res.Decision, nil
	})
	s.count(status, stop, started, sum)
}
