package runner

import (
	"context"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// advanceProject keeps the Board in step with pull requests.
//
// An issue card in In Review moves to Done when every pull request on its
// squad branch in that same repo is merged. An open pull request leaves the
// card in In Review: review and revision still belong to that pull request.
// A pull request closed without merging does too, including when another
// pull request on the branch did merge. A pull request opened from a
// different repository is not this Ticket's, even when the branch name matches.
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
		allMerged := false
		for _, pr := range prs {
			if !strings.EqualFold(pr.HeadRepo, it.Repo) {
				continue
			}
			if pr.State != "MERGED" {
				allMerged = false
				break
			}
			allMerged = true
		}
		if !allMerged {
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

// markResume sets ResumePM on In Progress and Planned parents whose children
// are all in Done. A truncated Board read does not: a child that did not fit
// on the page would make the parent look finished.
func (s *Sweep) markResume(cands []dispatch.Candidate, items []github.Item, columns map[string]string) {
	ready := parentsReady(items, columns)
	if s.snap.truncated {
		if len(ready) > 0 {
			s.say("  [skip] parents stay parked: the Board was not fully read, so a child may be missing")
		}
		return
	}
	for i := range cands {
		if ready[strings.ToLower(cands[i].Ref)] && (cands[i].Stage == dispatch.StageInProgress || cands[i].Stage == dispatch.StagePlanned) {
			cands[i].ResumePM = true
		}
	}
}

// childrenOf lists the child issues of parent that are on the Board.
// Titles are untrusted Ticket text.
func childrenOf(items []github.Item, parent string) []DoneChild {
	var out []DoneChild
	for _, it := range items {
		if it.Type != "ISSUE" || !strings.EqualFold(it.Parent, parent) {
			continue
		}
		out = append(out, DoneChild{Ref: ticketRef(it), Title: it.Title})
	}
	return out
}
