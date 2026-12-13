package runner

import (
	"context"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// advanceProject keeps the Board in step with pull requests.
//
// An issue card in In Review moves to Done when every pull request on its
// squad branch is merged. An open pull request leaves the card in In Review:
// review and revision still belong to that pull request. A pull request that
// was closed without merging does not count, so the card stays where it is.
//
// The move is recorded on items, which is the Board this Sweep is dispatching
// from, so a parent parked in In Progress sees the child as Done before the
// PM is considered.
func (s *Sweep) advanceProject(ctx context.Context, gh *github.Client, board *github.Project, cfg api.ConfigBody, items []github.Item, active []string) {
	if cfg.Board == nil || board == nil {
		return
	}
	stageOf := map[string]string{}
	for stage, col := range cfg.Board.Columns {
		stageOf[col] = stage
	}
	activeFold := map[string]bool{}
	for _, r := range active {
		activeFold[strings.ToLower(r)] = true
	}
	doneCol := cfg.Board.Columns["Done"]
	for i := range items {
		it := &items[i]
		if it.Type != "ISSUE" || !activeFold[strings.ToLower(it.Repo)] || stageOf[it.Status] != "In Review" {
			continue
		}
		ref := ticketRef(*it)
		prs, more, err := gh.PRsByHead(ctx, it.Repo, BranchFor(ref))
		if err != nil {
			s.Log.Warn("pull requests for ticket", "ticket", ref, "err", err)
			s.say("  [warn] %s: its pull requests could not be read", ref)
			continue
		}
		if more {
			s.say("  [warn] %s: its pull requests were not all returned, so the card stays in In Review", ref)
			continue
		}
		open, merged := 0, 0
		for _, pr := range prs {
			switch pr.State {
			case "OPEN":
				open++
			case "MERGED":
				merged++
			}
		}
		if open > 0 || merged == 0 {
			continue
		}
		if !s.moveCard(ctx, gh, board, cfg, it.ID, "Done") {
			continue
		}
		it.Status = doneCol
		s.say("  [done] %s: every pull request for it is merged", ref)
	}
}

// parentsReady reports parent Ticket refs, compared case-insensitively, whose
// child cards are all in Done. A card with no child on the Board is not
// included: In Progress is also where a person may leave a Ticket, and that
// Ticket stays put. The parent itself is handed back to the PM by dispatch;
// this does not move it.
func parentsReady(items []github.Item, columns map[string]string) map[string]bool {
	stageOf := map[string]string{}
	for stage, col := range columns {
		stageOf[col] = stage
	}
	children := map[string][]string{}
	for _, it := range items {
		if it.Type != "ISSUE" || it.Parent == "" {
			continue
		}
		children[strings.ToLower(it.Parent)] = append(children[strings.ToLower(it.Parent)], stageOf[it.Status])
	}
	ready := map[string]bool{}
	for parent, stages := range children {
		if len(stages) == 0 {
			continue
		}
		allDone := true
		for _, stage := range stages {
			if stage != "Done" {
				allDone = false
				break
			}
		}
		if allDone {
			ready[parent] = true
		}
	}
	return ready
}
