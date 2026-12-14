package runner

import (
	"context"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// handoffRetryCap is what the Runner does when the Hub refuses a Run because
// the Ticket has failed too many times in a row. The refusal alone leaves the
// card where it is, so every later Sweep asks again and is refused again.
// The card moves to Needs Human and the Ticket gets a comment that says why.
// The Hub is told only after the comment posts: that report closes the
// failure streak, and a silent card would clear it with nothing for a human
// to read. A comment that fails puts the card back, so the next Sweep tries
// this hand-off again.
func (s *Sweep) handoffRetryCap(ctx context.Context, sweepID, ticket, agent, detail string) {
	if ticketKnown(s.handed, ticket) {
		return
	}
	gh, board, cfg := s.workGH, s.workBoard, s.workCfg
	if board == nil || cfg.Board == nil {
		if b, view, ok := s.boardForRetryCap(ticket); ok {
			board, cfg = b, view
		}
	}
	if gh == nil || board == nil || cfg.Board == nil {
		s.say("  [warn] %s: retry cap reached, but this Sweep cannot move the card", ticket)
		return
	}
	wctx, cancel := bestEffortCtx(ctx)
	defer cancel()
	repo, num, err := splitTicketKey(ticket)
	if err != nil {
		s.say("  [warn] %s: could not move the card after the retry cap: %s", ticket, oneLine(err.Error()))
		return
	}
	col := cfg.Board.Columns["Needs Human"]
	if col == "" {
		s.say("  [warn] %s: could not move the card to Needs Human: the Board has no such column", ticket)
		return
	}
	// A Run earlier in this Sweep, or a person, may have moved the card since
	// the Sweep read the Board. Read it again before changing it.
	s.snap.ok = false
	items, err := s.boardNow(wctx, gh, board)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", "Needs Human", "err", err)
		}
		s.say("  [warn] %s: could not move the card to Needs Human", ticket)
		return
	}
	var item github.Item
	found := false
	for _, it := range items {
		if it.Type == "ISSUE" && strings.EqualFold(ticketRef(it), ticket) {
			item, found = it, true
			break
		}
	}
	if !found {
		s.say("  [warn] %s: retry cap reached, but the card is not on the Board", ticket)
		return
	}
	moved := false
	if item.Status != col {
		if err := gh.MoveItem(wctx, *board, item.ID, col); err != nil {
			if s.Log != nil {
				s.Log.Warn("move card", "stage", "Needs Human", "err", err)
			}
			s.say("  [warn] %s: could not move the card to Needs Human", ticket)
			return
		}
		s.snap.ok = false
		moved = true
	}
	from := ""
	if moved {
		from = item.Status
	}
	body := retryCapComment(agent, detail, from)
	if err := gh.Comment(wctx, repo, num, body); err != nil {
		if s.Log != nil {
			s.Log.Warn("retry cap comment", "err", err)
		}
		s.say("  [warn] %s: could not comment on the retry cap", ticket)
		if moved {
			s.restoreUnlessMoved(wctx, gh, board, ticket, item.ID, item.Status, col)
		}
		return
	}
	msg := detail
	if strings.TrimSpace(msg) == "" {
		msg = "the retry cap was reached; a human must look at this Ticket"
	}
	if err := s.event(ctx, EventTicketNeedsHuman, sweepID, ticket, msg); err != nil {
		if s.Log != nil {
			s.Log.Warn("needs human", "ticket", ticket, "err", err)
		}
		s.say("  [warn] %s: the Hub did not record that the card is in Needs Human, so its failure streak stays open", ticket)
		return
	}
	s.markHanded(ticket)
	s.say("  [needs-human] %s: retry cap, the card is in Needs Human", ticket)
}

// restoreUnlessMoved puts the card back in previous when the comment that
// justified the move did not post. A person may have moved it while that
// request was in flight; that newer column stands. When the Board cannot be
// read, the card goes back, which is the outcome a failed comment promises.
func (s *Sweep) restoreUnlessMoved(ctx context.Context, gh *github.Client, board *github.Project, ticket, itemID, previous, needsHuman string) {
	s.snap.ok = false
	items, err := s.boardNow(ctx, gh, board)
	if err != nil {
		s.moveBackTo(ctx, gh, board, itemID, previous)
		return
	}
	for _, it := range items {
		if it.ID != itemID {
			continue
		}
		if it.Status != needsHuman {
			s.say("  [warn] %s: left the card where it is: a person moved it while the comment was posting", ticket)
			return
		}
		s.moveBackTo(ctx, gh, board, itemID, previous)
		return
	}
	s.moveBackTo(ctx, gh, board, itemID, previous)
}

// moveBackTo puts a card back in the column it left when the comment that
// justified the move did not post. An empty previous column has nowhere to go.
func (s *Sweep) moveBackTo(ctx context.Context, gh *github.Client, board *github.Project, itemID, column string) {
	if board == nil || itemID == "" || column == "" {
		s.say("  [warn] could not move the card back: it had no column")
		return
	}
	if err := gh.MoveItem(ctx, *board, itemID, column); err != nil {
		if s.Log != nil {
			s.Log.Warn("move card", "stage", column, "err", err)
		}
		s.say("  [warn] could not move the card back to %s", column)
		return
	}
	s.snap.ok = false
}

func (s *Sweep) markHanded(ticket string) {
	if s.handed == nil {
		s.handed = map[string]bool{}
	}
	s.handed[ticket] = true
}

// retryCapComment is the issue comment for a Ticket the Hub will not run
// again until a human looks. from is the column the card just left, when this
// hand-off moved it. The kind is not one that waits for a reply: Needs Human
// is what stops the next Sweep.
func retryCapComment(agent, detail, from string) string {
	var b strings.Builder
	b.WriteString("<!-- squad:v1")
	if safeID(agent) {
		b.WriteString(" agent=" + agent)
	}
	b.WriteString(" kind=retry-cap -->\n\n")
	b.WriteString("**" + agentLabel(agent) + ":** This Ticket failed too many times in a row, so a human needs to look at it.\n\n")
	if from != "" {
		b.WriteString("The card was in " + boundText(from, 80) + " and is now in Needs Human. Move it back there when it should be tried again.\n\n")
	} else {
		b.WriteString("The card is in Needs Human. Move it back to the stage it was in when it should be tried again.\n\n")
	}
	b.WriteString("**Why:** " + boundText(detail, 2000) + "\n")
	return b.String()
}

func agentLabel(agent string) string {
	switch agent {
	case dispatch.AgentPM:
		return "PM"
	case dispatch.AgentPO:
		return "Product Owner"
	case dispatch.AgentArchitect:
		return "Architect"
	case AgentReviewer:
		return "Reviewer"
	}
	if strings.HasPrefix(agent, dispatch.ImplementationPrefix) {
		return "Implementation"
	}
	return "Squad"
}
