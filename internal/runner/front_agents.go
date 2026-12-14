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

// threadWindow is how many recent comments of a Ticket are read: the newest
// 30 by authorised authors (see github.Comment.Authorised). Strangers'
// comments are dropped while the conversation is read, so no flood of them can
// push an Agent's question or a human's answer out of the window.
const threadWindow = github.TrustedWindow

// waitingIn reports whether a Ticket's recent comments end with an Agent
// waiting for a human. The comments are the authorised ones only, so there is
// no window full of strangers to fail closed on: what is last is what counts.
func waitingIn(cs []github.Comment, self string) bool {
	return dispatch.WaitingForReply(dispatchComments(cs), self)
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
		cs, err := gh.IssueComments(ctx, repo, n, self)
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

// freshReadsPerRun bounds how many Tickets a Sweep re-reads (freshTicket) per
// Run it may start. A Ticket the Hub then refuses (retry cap, busy) costs its
// reads and no Run, so without a bound a Board full of them would cost
// requests on every Sweep, forever. Stranger-authored Tickets never get this
// far: they are dropped from the plan by their card (dispatchTickets).
const freshReadsPerRun = 4

// boardNow is the Board as it is now, read at most once between Runs: a Run
// can move cards, so Runs invalidate it (withRun), and Tickets skipped for
// other reasons share one read.
func (s *Sweep) boardNow(ctx context.Context, gh *github.Client, board *github.Project) ([]github.Item, error) {
	// An empty boardID is a snapshot a test built for this one Board. A set id
	// belongs to that Project, so a Sweep that reads several Boards does not
	// reuse the previous Project's cards.
	if s.snap.ok && (s.snap.boardID == "" || board == nil || s.snap.boardID == board.ID) {
		return s.snap.items, nil
	}
	items, more, err := gh.ListItems(ctx, board.ID, maxItems)
	if err != nil {
		return nil, err
	}
	id := ""
	if board != nil {
		id = board.ID
	}
	s.snap = boardSnapshot{boardID: id, items: items, ok: true, truncated: more}
	return items, nil
}

// boardSnapshot is the last read of one Board and whether it is still valid.
type boardSnapshot struct {
	boardID string
	items   []github.Item
	ok      bool
	// truncated is true when this read stopped at the page bound. A parent is
	// not handed back from a partial Board: a missing child would look finished.
	truncated bool
}

// freshTicket re-reads the Ticket, its card and its conversation right before
// a Run and says whether the entry still stands. The plan was made from reads
// taken at the start of the Sweep, and earlier Runs in the same Sweep take
// minutes: a human may have replied, moved the card or taken it to Needs
// Human since, and a Run on stale data would ignore that. The prompt is built
// from this read, never from the earlier one.
//
// It also holds the line on who wrote the Ticket. Fencing an issue's text in a
// prompt is not a control (ADR 0002), so a Ticket whose author is not
// authorised (github.Issue.AuthorTrusted: the Runner's own login, or OWNER,
// MEMBER or COLLABORATOR) never gets an Agent. No comment changes that: a
// maintainer who wants a stranger's idea worked on files their own issue. The
// check is the first thing after the issue is read, ahead of the comments and
// the Board, so a refusal is cheap; and the number of re-reads a Sweep makes is
// bounded by its Run allowance (freshReadsPerRun).
//
// Nothing printed names Ticket text; refusals print counts and refs only.
func (s *Sweep) freshTicket(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, e dispatch.Entry, itemID string, sum *WorkSummary) (freshTicket, bool) {
	if s.freshReads >= freshReadsPerRun*s.maxRuns() {
		s.say("  [skip] %s: this Sweep has re-read enough Tickets; it will be looked at next Sweep", e.Ticket)
		return freshTicket{}, false
	}
	s.freshReads++
	repo := dispatch.RepoOf(e.Ticket)
	n, _ := strconv.Atoi(e.Ticket[strings.LastIndex(e.Ticket, "#")+1:])
	self := s.selfLogin(ctx, gh)
	if self == "" {
		s.say("  [skip] %s: the Runner's login is unknown", e.Ticket)
		return freshTicket{}, false
	}
	is, err := gh.Issue(ctx, repo, n)
	if err != nil || !is.Open {
		sum.Failed++
		s.say("  [skip] %s: the Ticket cannot be read or is closed", e.Ticket)
		return freshTicket{}, false
	}
	if !is.AuthorTrusted(self) {
		s.say("  [not dispatched] %s: the author is not trusted", e.Ticket)
		return freshTicket{}, false
	}
	cs, cerr := gh.IssueComments(ctx, repo, n, self)
	if cerr != nil {
		s.say("  [skip] %s: its comments cannot be read", e.Ticket)
		return freshTicket{}, false
	}
	// The card: still in a Stage and Role this Agent acts on, not waiting.
	// A parent parked in In Progress was planned from the Board at the start
	// of the Sweep. Pull-request work since then can take long enough for a
	// child to leave Done, so that parent is checked against a new read.
	cardOn := func(items []github.Item) (github.Item, bool, string) {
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
		return item, found, stage
	}
	stale := s.snap.ok
	items, err := s.boardNow(ctx, gh, board)
	if err != nil {
		s.say("  [skip] %s: the Board cannot be read", e.Ticket)
		return freshTicket{}, false
	}
	item, found, stage := cardOn(items)
	if stale && found && e.Agent == dispatch.AgentPM && (stage == dispatch.StageInProgress || stage == dispatch.StagePlanned) {
		s.snap.ok = false
		items, err = s.boardNow(ctx, gh, board)
		if err != nil {
			s.say("  [skip] %s: the Board cannot be read", e.Ticket)
			return freshTicket{}, false
		}
		item, found, stage = cardOn(items)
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
	// ResumePM has to be set again here. Allowed refuses the PM on In Progress
	// and Planned without it, and the plan's candidate is not this one.
	if (stage == dispatch.StageInProgress || stage == dispatch.StagePlanned) && !s.snap.truncated &&
		parentsReady(items, cfg.Board.Columns)[strings.ToLower(e.Ticket)] {
		cand.ResumePM = true
	}
	if !found || !slices.Contains(cand.Allowed(), e.Agent) {
		s.say("  [skip] %s: it changed since the Sweep began and no longer needs the %s", e.Ticket, e.Agent)
		return freshTicket{}, false
	}
	return freshTicket{Ticket: Ticket{Key: e.Ticket, Title: is.Title, Body: is.Body}, Thread: trustedThread(cs, self), Item: item}, true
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
	status, stop := s.withRun(ctx, sweepID, e.Ticket, dispatch.RepoOf(e.Ticket), dispatch.AgentPO, modelOf(po.Claude, po.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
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
	// The Architect judges a trusted request and its answer is an opinion a
	// human reads, so it may see the whole conversation, strangers' comments
	// labelled as context only. Best effort: without it the Architect still has
	// the trusted conversation. (The gate on a PR does not get this: its
	// "accepted list" becomes instructions for the Implementation Agent, so
	// words of strangers stay out of its prompt.)
	if n, err := strconv.Atoi(e.Ticket[strings.LastIndex(e.Ticket, "#")+1:]); err == nil {
		if full, err := gh.IssueThreadFull(ctx, repo, n, s.selfLogin(ctx, gh)); err == nil {
			job.Context = full
		}
	}
	var needsHuman bool
	status, stop := s.withRun(ctx, sweepID, e.Ticket, repo, dispatch.AgentArchitect, modelOf(arch.Claude, arch.Grok), func(rctx context.Context, runID string) (api.RunFinishRequest, string, error) {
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
	if !moved {
		return
	}
	if err := s.event(ctx, EventTicketNeedsHuman, sweepID, ticket, "an Agent moved the Ticket to Needs Human"); err != nil {
		if s.Log != nil {
			s.Log.Warn("needs human", "ticket", ticket, "err", err)
		}
		s.say("  [warn] %s: the Hub did not record that the card is in Needs Human, so its failure streak stays open", ticket)
		return
	}
	s.say("  [needs-human] %s: the card is in Needs Human", ticket)
}

// EventTicketNeedsHuman is the Hub event for a Ticket in Needs Human, as
// "pr.needs-human" is for a pull request.
const EventTicketNeedsHuman = "ticket.needs-human"
