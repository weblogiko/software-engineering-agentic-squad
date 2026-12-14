package api

import (
	"fmt"
	"strings"
)

// validateBoards checks shape 2. repos is the squad-wide set, keyed by lower name.
// columns is false while init has not created the new Board's columns yet.
func (c ConfigBody) validateBoards(columns bool, repos map[string]bool) error {
	seen := map[string]bool{}
	attached := map[string]bool{}
	for i, b := range c.Boards {
		label := boardLabel(b.Owner, b.Project, i)
		if b.Kind != BoardKindGitHubProjects {
			return fmt.Errorf("boards: %s: kind %q is not supported (only %s)", label, b.Kind, BoardKindGitHubProjects)
		}
		if !ownerRE.MatchString(b.Owner) {
			return fmt.Errorf("boards: %s: owner %q is not a valid GitHub login", label, b.Owner)
		}
		if b.Project < 1 {
			return fmt.Errorf("boards: %s: project must be a Project number of 1 or more", label)
		}
		id := b.Kind + "\x00" + strings.ToLower(b.Owner) + "\x00" + fmt.Sprintf("%d", b.Project)
		if seen[id] {
			return fmt.Errorf("boards: %s/%d is listed twice", b.Owner, b.Project)
		}
		seen[id] = true
		if columns {
			if err := b.Ref().validateColumns(); err != nil {
				return fmt.Errorf("boards: %s: %s", label, strings.TrimPrefix(err.Error(), "board."))
			}
		}
		onBoard := map[string]bool{}
		for _, name := range b.Repos {
			key := strings.ToLower(name)
			if onBoard[key] {
				return fmt.Errorf("boards: %s: repo %q is listed twice", label, name)
			}
			onBoard[key] = true
			if !repos[key] {
				return fmt.Errorf("boards: %s: repo %q is not monitored", label, name)
			}
			attached[key] = true
		}
	}
	for _, r := range c.Repos {
		if !attached[strings.ToLower(r.FullName)] {
			return fmt.Errorf("repos: %q is not attached to a board", r.FullName)
		}
	}
	return nil
}

func boardLabel(owner string, project, index int) string {
	if ownerRE.MatchString(owner) && project >= 1 {
		return fmt.Sprintf("%s/%d", owner, project)
	}
	return fmt.Sprintf("entry %d", index+1)
}
