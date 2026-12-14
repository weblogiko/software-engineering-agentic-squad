package runner

import (
	"context"
	"fmt"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// sweepBoard is one Board this Sweep reads, in config order.
type sweepBoard struct {
	ref      api.BoardRef
	repos    []string
	explicit bool // shape 2, including a one-element boards array
	allRepos bool // shape 1: every monitored repo is attached
	project  github.Project
	items    []github.Item
	// truncated is this Board's page bound, not an open-PR page.
	truncated bool
}

func (b sweepBoard) checkName(part string) string {
	if !b.explicit {
		return "board: " + part
	}
	return fmt.Sprintf("board %s/%d: %s", b.ref.Owner, b.ref.Project, part)
}

func boardsFrom(cfg api.ConfigBody) []sweepBoard {
	if cfg.Board == nil && len(cfg.Boards) > 0 {
		out := make([]sweepBoard, len(cfg.Boards))
		for i, b := range cfg.Boards {
			out[i] = sweepBoard{ref: b.Ref(), repos: append([]string{}, b.Repos...), explicit: true}
		}
		return out
	}
	if cfg.Board != nil {
		return []sweepBoard{{ref: *cfg.Board, allRepos: true}}
	}
	return nil
}

// attached is the active monitored repos this Board may work. Shape 1 is all of them.
func (b sweepBoard) attached(active []string) []string {
	if b.allRepos {
		return active
	}
	var out []string
	for _, a := range active {
		for _, n := range b.repos {
			if strings.EqualFold(a, n) {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

// workExplicit runs Agents across every Board in a shape-2 body. Pull-request
// work stays once, over every active repo. A Ticket on two Boards is left
// where it is. When more than one Board is configured and any read is
// truncated, nothing is dispatched or moved (ADR 0007).
func (s *Sweep) workExplicit(ctx context.Context, sweepID string, gh *github.Client, cfg api.ConfigBody, boards []sweepBoard, active []string) WorkSummary {
	s.freshReads = 0
	s.workGH = gh
	s.workBoards = boards
	s.handed = map[string]bool{}
	defer func() {
		s.workGH, s.workBoard, s.handed = nil, nil, nil
		s.workCfg = api.ConfigBody{}
		s.workBoards = nil
		s.snap = boardSnapshot{}
	}()
	needsHuman := s.reportNeedsHuman(ctx, sweepID, boards)
	drop, warnings := overlappedTickets(boards)
	for _, w := range warnings {
		s.say("  [warn] %s", w)
	}
	anyTrunc := false
	for _, b := range boards {
		if b.truncated {
			anyTrunc = true
		}
	}
	block := len(boards) > 1 && anyTrunc
	if block {
		s.say("  [warn] a Board was not fully read, so this Sweep will not dispatch or move Tickets")
	}

	type prepared struct {
		project   github.Project
		ref       api.BoardRef
		items     []github.Item
		active    []string
		truncated bool
	}
	var prep []prepared
	if !block {
		for _, b := range boards {
			p := prepared{
				project: b.project, ref: b.ref,
				items: dropTickets(b.items, drop), active: b.attached(active), truncated: b.truncated,
			}
			view := cfg
			view.Board = &p.ref
			s.advanceProject(ctx, gh, &p.project, view, p.items, p.active)
			prep = append(prep, p)
		}
	}
	sum, started, stopped := s.workPRs(ctx, sweepID, gh, active, cfg.Repos, cfg.EnabledAgents, needsHuman)
	if !stopped && !block {
		for i := range prep {
			view := cfg
			view.Board = &prep[i].ref
			s.workBoard = &prep[i].project
			s.workCfg = view
			s.snap = boardSnapshot{boardID: prep[i].project.ID, items: prep[i].items, ok: true, truncated: prep[i].truncated}
			s.dispatchTickets(ctx, sweepID, gh, &prep[i].project, view, prep[i].items, prep[i].active, &started, &sum)
		}
	}
	return sum
}

// overlappedTickets lists issue Tickets that sit on two or more configured
// Boards. drop is keyed by the lower-cased ref. warnings are for open issues
// only, and carry the ref plus each owner/number, never Ticket text.
func overlappedTickets(boards []sweepBoard) (drop map[string]bool, warnings []string) {
	type hit struct {
		ref    string
		places []string
		open   bool
	}
	by := map[string]*hit{}
	var order []string
	for _, b := range boards {
		place := fmt.Sprintf("%s/%d", b.ref.Owner, b.ref.Project)
		seenHere := map[string]bool{}
		for _, it := range b.items {
			if !strings.EqualFold(it.Type, "ISSUE") || it.Repo == "" || it.Number <= 0 {
				continue
			}
			key := strings.ToLower(ticketRef(it))
			if seenHere[key] {
				continue
			}
			seenHere[key] = true
			h := by[key]
			if h == nil {
				h = &hit{ref: ticketRef(it)}
				by[key] = h
				order = append(order, key)
			}
			h.places = append(h.places, place)
			if strings.EqualFold(it.State, "OPEN") {
				h.open = true
			}
		}
	}
	drop = map[string]bool{}
	for _, key := range order {
		h := by[key]
		if len(h.places) < 2 {
			continue
		}
		drop[key] = true
		if h.open {
			warnings = append(warnings, fmt.Sprintf("%s: on more than one Board (%s)", h.ref, strings.Join(h.places, ", ")))
		}
	}
	return drop, warnings
}

// boardForRetryCap is the one Board a retry-cap handoff may move. Pull-request
// work runs once, before any Board is current. A Ticket on two Boards is left
// where it is, and a Board that does not attach the repo is not a place to put
// the card in Needs Human (ADR 0007).
func (s *Sweep) boardForRetryCap(ticket string) (*github.Project, api.ConfigBody, bool) {
	repo, _, err := splitTicketKey(ticket)
	if err != nil {
		return nil, api.ConfigBody{}, false
	}
	var found *sweepBoard
	for i := range s.workBoards {
		b := &s.workBoards[i]
		if !boardHasIssue(b.items, ticket) {
			continue
		}
		if found != nil {
			return nil, api.ConfigBody{}, false
		}
		found = b
	}
	if found == nil || !found.attaches(repo) {
		return nil, api.ConfigBody{}, false
	}
	ref := found.ref
	return &found.project, api.ConfigBody{Board: &ref}, true
}

func (b sweepBoard) attaches(repo string) bool {
	if b.allRepos {
		return true
	}
	for _, n := range b.repos {
		if strings.EqualFold(n, repo) {
			return true
		}
	}
	return false
}

func boardHasIssue(items []github.Item, ticket string) bool {
	for _, it := range items {
		if strings.EqualFold(it.Type, "ISSUE") && it.Repo != "" && it.Number > 0 && strings.EqualFold(ticketRef(it), ticket) {
			return true
		}
	}
	return false
}

func dropTickets(items []github.Item, drop map[string]bool) []github.Item {
	if len(drop) == 0 {
		return items
	}
	out := make([]github.Item, 0, len(items))
	for _, it := range items {
		if strings.EqualFold(it.Type, "ISSUE") && it.Repo != "" && it.Number > 0 && drop[strings.ToLower(ticketRef(it))] {
			continue
		}
		out = append(out, it)
	}
	return out
}
