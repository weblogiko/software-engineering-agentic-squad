package cli

import (
	"fmt"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// flagUseError is a wrong invocation of squad init. It exits 2 and writes nothing.
type flagUseError struct{ msg string }

func (e flagUseError) Error() string { return e.msg }

// boardPlan is which Project this init run ensures columns on.
type boardPlan struct {
	touch        bool
	columnIndex  int // index into Boards, or -1 for the single board field
	owner        string
	project      int
	warnEmptyNew bool
	mode         string // single, add, update, or none
}

// planFromFlags applies --board, --update-board and --repos to the stored body.
// The result's new Board has an empty column map until apply fills it.
func planFromFlags(base api.ConfigBody, f initFlags) (api.ConfigBody, boardPlan, error) {
	body := cloneConfig(base)
	if f.agents != "" {
		body.EnabledAgents = splitList(f.agents)
	}
	update := strings.TrimSpace(f.updateBoard.value)
	if f.updateBoard.sets > 0 && update == "" {
		return body, boardPlan{}, flagUseError{"--update-board requires owner/number"}
	}
	board := strings.TrimSpace(f.board)
	explicit := base.Board == nil && len(base.Boards) > 0

	if explicit {
		if board != "" {
			return body, boardPlan{}, flagUseError{"the config stores boards; pass --update-board owner/number"}
		}
		if f.reposSet && update == "" {
			return body, boardPlan{}, flagUseError{"--repos replaces one Board's repos; pass --update-board owner/number"}
		}
		if update == "" {
			return body, boardPlan{touch: false, columnIndex: -1, mode: "none"}, nil
		}
		owner, n, err := parseBoard(update)
		if err != nil {
			return body, boardPlan{}, flagUseError{"--update-board: " + err.Error()}
		}
		return updateBoardEntry(body, owner, n, parseRepos(f.repos), f.reposSet)
	}

	name, fromUpdate := board, false
	if update != "" {
		name, fromUpdate = update, true
	}
	if name == "" {
		if body.Board == nil {
			return body, boardPlan{}, flagUseError{"a Board is required: pass --board owner/number"}
		}
		if f.repos != "" {
			body.Repos = parseRepos(f.repos)
		}
		return body, boardPlan{touch: true, columnIndex: -1, owner: body.Board.Owner, project: body.Board.Project, mode: "single"}, nil
	}
	owner, n, err := parseBoard(name)
	if err != nil {
		flag := "--board"
		if fromUpdate {
			flag = "--update-board"
		}
		return body, boardPlan{}, flagUseError{flag + ": " + err.Error()}
	}
	if body.Board == nil {
		body.Board = &api.BoardRef{Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n, Columns: map[string]string{}}
		if f.repos != "" {
			body.Repos = parseRepos(f.repos)
		}
		return body, boardPlan{touch: true, columnIndex: -1, owner: owner, project: n, mode: "single"}, nil
	}
	same := strings.EqualFold(body.Board.Owner, owner) && body.Board.Project == n
	switch {
	case fromUpdate && !same:
		return addSecondBoard(body, owner, n, parseRepos(f.repos))
	case same:
		if f.repos != "" {
			body.Repos = parseRepos(f.repos)
		}
		return body, boardPlan{touch: true, columnIndex: -1, owner: body.Board.Owner, project: body.Board.Project, mode: "single"}, nil
	default:
		body.Board = &api.BoardRef{Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n, Columns: map[string]string{}}
		if f.repos != "" {
			body.Repos = parseRepos(f.repos)
		}
		return body, boardPlan{touch: true, columnIndex: -1, owner: owner, project: n, mode: "single"}, nil
	}
}

// addSecondBoard keeps the shape-1 Board as boards[0] and appends the named one.
// listed is the new Board's attachment; an empty list leaves it with no repos.
func addSecondBoard(base api.ConfigBody, owner string, n int, listed []api.RepoRef) (api.ConfigBody, boardPlan, error) {
	body := cloneConfig(base)
	names, err := spellAttachment(body.Repos, listed)
	if err != nil {
		return body, boardPlan{}, err
	}
	kept := api.BoardEntry{
		Kind: body.Board.Kind, Owner: body.Board.Owner, Project: body.Board.Project,
		Columns: copyColumns(body.Board.Columns), Repos: repoNames(body.Repos),
	}
	if kept.Kind == "" {
		kept.Kind = api.BoardKindGitHubProjects
	}
	if kept.Repos == nil {
		kept.Repos = []string{}
	}
	added := api.BoardEntry{
		Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n,
		Columns: map[string]string{}, Repos: names,
	}
	squad, err := unionSquad(body.Repos, [][]string{kept.Repos, added.Repos}, listed)
	if err != nil {
		return body, boardPlan{}, err
	}
	body.Board = nil
	body.Boards = []api.BoardEntry{kept, added}
	body.Repos = squad
	return body, boardPlan{touch: true, columnIndex: 1, owner: owner, project: n, warnEmptyNew: len(names) == 0, mode: "add"}, nil
}

// updateBoardEntry finds or appends one entry of a shape-2 body.
// reposProvided distinguishes an omitted --repos from --repos=.
func updateBoardEntry(base api.ConfigBody, owner string, n int, listed []api.RepoRef, reposProvided bool) (api.ConfigBody, boardPlan, error) {
	body := cloneConfig(base)
	idx := findBoard(body.Boards, owner, n)
	fresh := idx < 0
	if reposProvided || fresh {
		names, err := spellAttachment(body.Repos, listed)
		if err != nil {
			return body, boardPlan{}, err
		}
		if fresh {
			body.Boards = append(body.Boards, api.BoardEntry{
				Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n,
				Columns: map[string]string{}, Repos: names,
			})
			idx = len(body.Boards) - 1
		} else {
			body.Boards[idx].Repos = names
		}
	}
	var lists [][]string
	for _, b := range body.Boards {
		lists = append(lists, b.Repos)
	}
	var stacked []api.RepoRef
	if reposProvided {
		stacked = listed
	}
	squad, err := unionSquad(body.Repos, lists, stacked)
	if err != nil {
		return body, boardPlan{}, err
	}
	body.Repos = squad
	return body, boardPlan{
		touch: true, columnIndex: idx, owner: body.Boards[idx].Owner, project: body.Boards[idx].Project,
		warnEmptyNew: fresh && len(body.Boards[idx].Repos) == 0, mode: "update",
	}, nil
}

func findBoard(boards []api.BoardEntry, owner string, n int) int {
	for i, b := range boards {
		if strings.EqualFold(b.Owner, owner) && b.Project == n {
			return i
		}
	}
	return -1
}

// spellAttachment returns repo names for one Board. A repo already monitored
// keeps its stored spelling, and a different stack fails the run.
func spellAttachment(prev []api.RepoRef, listed []api.RepoRef) ([]string, error) {
	names := []string{}
	seen := map[string]bool{}
	for _, r := range listed {
		key := strings.ToLower(r.FullName)
		if seen[key] {
			return nil, fmt.Errorf("repo %s is listed twice", r.FullName)
		}
		seen[key] = true
		spelled := r.FullName
		for _, p := range prev {
			if !strings.EqualFold(p.FullName, r.FullName) {
				continue
			}
			if r.Stack != "" && p.Stack != r.Stack {
				return nil, fmt.Errorf("repo %s is stored with stack %s, not %s", p.FullName, p.Stack, r.Stack)
			}
			spelled = p.FullName
			break
		}
		names = append(names, spelled)
	}
	return names, nil
}

// unionSquad is the monitored list after an attachment change. Names already
// monitored keep their order, spelling and stack. Names new in listed are
// appended in that order. A name no Board attaches is dropped.
func unionSquad(prev []api.RepoRef, attachments [][]string, listed []api.RepoRef) ([]api.RepoRef, error) {
	attached := map[string]bool{}
	for _, list := range attachments {
		for _, n := range list {
			attached[strings.ToLower(n)] = true
		}
	}
	var out []api.RepoRef
	seen := map[string]bool{}
	for _, r := range prev {
		if !attached[strings.ToLower(r.FullName)] {
			continue
		}
		out = append(out, r)
		seen[strings.ToLower(r.FullName)] = true
	}
	for _, r := range listed {
		key := strings.ToLower(r.FullName)
		if seen[key] || !attached[key] {
			continue
		}
		out = append(out, api.RepoRef{FullName: r.FullName, Stack: r.Stack})
		seen[key] = true
	}
	if out == nil {
		out = []api.RepoRef{}
	}
	return out, nil
}

func repoNames(repos []api.RepoRef) []string {
	var names []string
	for _, r := range repos {
		names = append(names, r.FullName)
	}
	if names == nil {
		names = []string{}
	}
	return names
}

func copyColumns(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// reposOf returns the squad-wide records for the names attached to one Board.
func reposOf(repos []api.RepoRef, names []string) []api.RepoRef {
	var out []api.RepoRef
	for _, n := range names {
		found := false
		for _, r := range repos {
			if strings.EqualFold(r.FullName, n) {
				out = append(out, r)
				found = true
				break
			}
		}
		if !found {
			out = append(out, api.RepoRef{FullName: n})
		}
	}
	return out
}
