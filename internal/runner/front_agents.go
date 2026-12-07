package runner

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// threadWindow is how many recent comments of a Ticket are read.
const threadWindow = 30

// waitingIn reports whether a Ticket's recent comments end with an Agent
// waiting for a human. It fails closed on a full window: if the window holds
// no comment that counts (the Runner's or a trusted human's), thirty
// untrusted comments may have pushed the Agent's question out of view, and
// the Ticket is treated as waiting. A trusted human comment later lifts that.
func waitingIn(cs []github.Comment, self string) bool {
	dc := dispatchComments(cs)
	if dispatch.WaitingForReply(dc, self) {
		return true
	}
	return len(cs) >= threadWindow && !dispatch.HasCounted(dc, self)
}

// readThreads reads the conversation of every Ticket in Refining that an Agent
// could act on and marks the ones waiting for a human reply, so that dispatch
// leaves them alone. It fails closed: a Ticket whose comments cannot be read
// is marked waiting, because running an Agent that cannot see a human's
// answer, or asking twice, costs more than skipping one Sweep. Cards no built
// Agent could act on are not read, and nothing is read once the Sweep's Run
// allowance is used up. The prompt's conversation is not taken from here: the
// dispatcher reads it again just before the Run (see freshTicket).
func (s *Sweep) readThreads(ctx context.Context, gh *github.Client, cands []dispatch.Candidate, started int) {
	if started >= s.maxRuns() {
		return
	}
	self := ""
	selfRead := false
	for i := range cands {
		c := &cands[i]
		if c.Stage != dispatch.StageRefining || c.NeedsHuman {
			continue
		}
		// Role and Stage admit an Agent, and that Agent can be built.
		switch a := c.Allowed(); {
		case len(a) == 0:
			continue
		case a[0] == dispatch.AgentPO && s.Workers.PO == nil, a[0] == dispatch.AgentArchitect && s.Workers.Architect == nil:
			continue
		}
		if !selfRead {
			selfRead = true
			self = s.selfLogin(ctx, gh)
		}
		repo := dispatch.RepoOf(c.Ref)
		n, _ := strconv.Atoi(c.Ref[strings.LastIndex(c.Ref, "#")+1:])
		cs, err := gh.IssueComments(ctx, repo, n, threadWindow)
		if err != nil || self == "" {
			c.WaitingForReply = true
			s.say("  [skip] %s: its comments cannot be read", c.Ref)
			continue
		}
		c.WaitingForReply = waitingIn(cs, self)
	}
}

// selfLogin is the Runner's GitHub login, read once per Sweep. "" when it
// cannot be read; callers then fail closed.
func (s *Sweep) selfLogin(ctx context.Context, gh *github.Client) string {
	if s.viewer == "" {
		v, err := gh.Viewer(ctx)
		if err != nil {
			s.Log.Warn("viewer", "err", err)
			return ""
		}
		s.viewer = v.Login
	}
	return s.viewer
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

// freshTicket is what a dispatcher knows about a Ticket just before it starts
// a Run, read again at that moment.
type freshTicket struct {
	Ticket Ticket
	Thread []ThreadComment // what may reach a prompt: the trusted conversation
	Item   github.Item     // the card as it is now
}

// freshTicket re-reads the Ticket, its card and its conversation right before
// a Run and says whether the entry still stands. The plan was made from reads
// taken at the start of the Sweep, and earlier Runs in the same Sweep take
// minutes: a human may have replied, moved the card or taken it to Needs
// Human since, and a Run on stale data would ignore that. The prompt is built
// from this read, never from the earlier one.
//
// It also holds the line on who wrote the Ticket. Fencing an issue's text in a
// prompt is not a control (ADR 0002), so a Ticket opened by someone who is
// neither the Runner nor trusted (github.Comment.Trusted's rule) gets no
// Agent, unless a trusted human has commented on it: a maintainer adopting a
// stranger's issue by commenting is the intended unlock. Limit: the issue
// body can still be edited after a human adopted it or moved the card to Ready;
// GitHub offers no cheap "edited since" signal, so that is not guarded here.
//
// Nothing printed names Ticket text; refusals print counts and refs only.
func (s *Sweep) freshTicket(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, sum *WorkSummary) (freshTicket, bool) {
	repo := dispatch.RepoOf(e.Ticket)
	n, _ := strconv.Atoi(e.Ticket[strings.LastIndex(e.Ticket, "#")+1:])
	is, err := gh.Issue(ctx, repo, n)
	if err != nil || !is.Open {
		sum.Failed++
		s.say("  [skip] %s: the Ticket cannot be read or is closed", e.Ticket)
		return freshTicket{}, false
	}
	self := s.selfLogin(ctx, gh)
	cs, cerr := gh.IssueComments(ctx, repo, n, threadWindow)
	if cerr != nil || self == "" {
		s.say("  [skip] %s: its comments cannot be read", e.Ticket)
		return freshTicket{}, false
	}
	// The card: still in a Stage and Role this Agent acts on, not waiting.
	items, _, err := gh.ListItems(ctx, board.ID, maxItems)
	if err != nil {
		s.say("  [skip] %s: the Board cannot be read", e.Ticket)
		return freshTicket{}, false
	}
	var item github.Item
	found := false
	for _, it := range items {
		if it.ID == itemID {
			item, found = it, true
		}
	}
	stage := ""
	for st, col := range cfg.Board.Columns {
		if found && col == item.Status {
			stage = st
		}
	}
	stack := ""
	for _, r := range cfg.Repos {
		if strings.EqualFold(r.FullName, repo) {
			stack = r.Stack
		}
	}
	cand := dispatch.Candidate{Ref: e.Ticket, Stage: stage, Role: item.Role, Stack: stack, NeedsHuman: stage == "Needs Human"}
	if stage == dispatch.StageRefining {
		cand.WaitingForReply = waitingIn(cs, self)
	}
	if !found || !slices.Contains(cand.Allowed(), e.Agent) {
		s.say("  [skip] %s: it changed since the Sweep began and no longer needs the %s", e.Ticket, e.Agent)
		return freshTicket{}, false
	}
	if !is.AuthorTrusted() && !strings.EqualFold(is.Author, self) && !adopted(cs, self) {
		s.say("  [not dispatched] %s: the author is not trusted", e.Ticket)
		return freshTicket{}, false
	}
	return freshTicket{Ticket: Ticket{Key: e.Ticket, Title: is.Title, Body: is.Body}, Thread: trustedThread(cs, self), Item: item}, true
}

// adopted reports whether a trusted human other than the Runner has commented:
// the maintainer's way to say a stranger's Ticket may be worked on.
func adopted(cs []github.Comment, self string) bool {
	for _, c := range cs {
		if c.Trusted() && !strings.EqualFold(c.Author, self) {
			return true
		}
	}
	return false
}

// dispatchPO runs the Product Owner on one Ticket in Refining.
func (s *Sweep) dispatchPO(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, started *int, sum *WorkSummary) {
	if s.Workers.PO == nil {
		return
	}
	ft, ok := s.freshTicket(ctx, gh, board, cfg, e, itemID, sum)
	if !ok {
		return
	}
	po := s.Workers.PO(gh)
	job := RefineJob{
		Ticket: ft.Ticket, Comments: ft.Thread, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID,
		// ask_architect is accepted only when an Architect can answer.
		ArchitectEnabled: s.architectOn(cfg),
	}
	var needsHuman bool
	status, stop := s.withRun(ctx, sweepID, e.Ticket, dispatch.RepoOf(e.Ticket), dispatch.AgentPO, po.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		job.RunID = runID
		res, err := po.Refine(rctx, job)
		needsHuman = res.NeedsHuman
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		if res.Outcome != Refined {
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
		return res.Run.Finish(), res.Decision, nil
	})
	s.ticketNeedsHuman(ctx, sweepID, e.Ticket, needsHuman)
	s.count(status, stop, started, sum)
}

// dispatchArchitect runs the Architect on one Ticket in Refining.
func (s *Sweep) dispatchArchitect(ctx context.Context, sweepID string, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, started *int, sum *WorkSummary) {
	if s.Workers.Architect == nil {
		return
	}
	repo := dispatch.RepoOf(e.Ticket)
	arch, err := s.Workers.Architect(repo, gh)
	if err != nil {
		s.say("  [skip] %s: %s", e.Ticket, oneLine(err.Error()))
		return
	}
	ft, ok := s.freshTicket(ctx, gh, board, cfg, e, itemID, sum)
	if !ok {
		return
	}
	info, err := gh.Repo(ctx, repo)
	if err != nil {
		s.say("  [skip] %s: %s", repo, oneLine(err.Error()))
		return
	}
	job := ArchitectJob{Repo: repo, Base: info.DefaultBranch, Ticket: ft.Ticket, Comments: ft.Thread, Board: *board, Columns: cfg.Board.Columns, ItemID: itemID}
	var needsHuman bool
	status, stop := s.withRun(ctx, sweepID, e.Ticket, repo, dispatch.AgentArchitect, arch.Claude.Model, func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
		job.RunID = runID
		res, err := arch.Judge(rctx, job)
		needsHuman = res.NeedsHuman
		if err != nil {
			return failWith(res.Run, err), "", err
		}
		if res.Outcome != Judged {
			return failWith(res.Run, errors.New(res.Detail)), "", nil
		}
		return res.Run.Finish(), res.Decision, nil
	})
	s.ticketNeedsHuman(ctx, sweepID, e.Ticket, needsHuman)
	s.count(status, stop, started, sum)
}

// architectOn is true when the Architect is enabled in the Hub config and the
// Runner can build one.
func (s *Sweep) architectOn(cfg api.ConfigBody) bool {
	return s.Workers.Architect != nil && slices.Contains(cfg.EnabledAgents, dispatch.AgentArchitect)
}

// ticketNeedsHuman tells the Hub that the Runner moved a Ticket's card to
// Needs Human, so the Hub's Needs Human page lists it. Counts and the ref
// only: no Agent text.
func (s *Sweep) ticketNeedsHuman(ctx context.Context, sweepID, ticket string, moved bool) {
	if moved {
		s.event(ctx, EventTicketNeedsHuman, sweepID, ticket, "an Agent moved the Ticket to Needs Human")
	}
}

// EventTicketNeedsHuman is the Hub event for a Ticket in Needs Human, as
// "pr.needs-human" is for a pull request.
const EventTicketNeedsHuman = "ticket.needs-human"
