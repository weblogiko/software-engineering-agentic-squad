package cli

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

func (w *initWorld) mustInit(stdin string, args ...string) {
	w.t.Helper()
	if code := w.init(stdin, args...); code != 0 {
		w.t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
}

func (w *initWorld) addSecondProject() *githubtest.Project {
	w.t.Helper()
	w.gh.AddRepo("acme/web", githubtest.Protection{Mode: "classic", Conversation: true})
	return w.gh.AddProject("acme", 2)
}

func TestInitUpdateBoardOnEmptyConfigWritesShape1(t *testing.T) {
	w := newInitWorld(t)
	args := []string{"--non-interactive", "--platforms", "claude", "--update-board", "acme/1", "--repos", "acme/api:go", "--agents", "implementation-go", "--token-stdin"}
	w.mustInit(initToken+"\n", args...)
	c := w.hubConfig()
	if c.Body.Board == nil || c.Body.Board.Owner != "acme" || c.Body.Board.Project != 1 || len(c.Body.Boards) != 0 {
		t.Fatalf("an empty config grows one Board, not a boards array: %+v", c.Body)
	}
	if len(c.Body.Repos) != 1 || c.Body.Repos[0].FullName != "acme/api" {
		t.Fatalf("repos %+v", c.Body.Repos)
	}
}

func TestInitUpdateBoardKeepsShape1AndReplacesRepos(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.gh.ResetCounts()
	w.mustInit("", "--non-interactive", "--update-board", "Acme/1", "--repos", "acme/api:go,acme/web:javascript")
	c := w.hubConfig()
	if c.Version != 3 || c.Body.Board == nil || c.Body.Board.Owner != "acme" || len(c.Body.Boards) != 0 {
		t.Fatalf("the only Board stays the single board, spelling included: version %d %+v", c.Version, c.Body)
	}
	if c.Body.Board.Columns["To Do"] != "Todo" || c.Body.Board.Columns["Ready"] != "Ready" {
		t.Fatalf("columns were wiped: %v", c.Body.Board.Columns)
	}
	if len(c.Body.Repos) != 2 || c.Body.Repos[1].FullName != "acme/web" || c.Body.Repos[1].Stack != "javascript" {
		t.Fatalf("repos %+v", c.Body.Repos)
	}
	if !strings.Contains(w.out.String(), "[unchanged] Board columns") {
		t.Fatalf("column line:\n%s", w.out)
	}
}

func TestInitUpdateBoardAddsASecondBoard(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	keptCols := w.hubConfig().Body.Board.Columns
	w.addSecondProject()
	w.gh.Lock()
	keptOptions := len(w.project.Options)
	var rest []*githubtest.Project
	for _, p := range w.gh.Projects {
		if p != w.project {
			rest = append(rest, p)
		}
	}
	w.gh.Projects = rest
	w.gh.Unlock()
	w.gh.ResetCounts()

	w.mustInit("", "--non-interactive", "--update-board", "acme/2", "--repos", "acme/web:javascript")
	if w.gh.Mutations == 0 {
		t.Fatal("the new Board's missing columns were not added")
	}
	w.gh.Lock()
	if len(w.project.Options) != keptOptions {
		t.Errorf("the Board that was kept was changed (%d options, was %d)", len(w.project.Options), keptOptions)
	}
	w.gh.Unlock()
	out := w.out.String()
	if !strings.Contains(out, "[done] Board acme/2: added column(s)") || strings.Contains(out, "[done] Board: added column") {
		t.Fatalf("column line:\n%s", out)
	}
	c := w.hubConfig()
	if c.Version != 3 || c.Body.Board != nil || len(c.Body.Boards) != 2 {
		t.Fatalf("want shape 2 with two Boards: %+v", c.Body)
	}
	first, second := c.Body.Boards[0], c.Body.Boards[1]
	if first.Owner != "acme" || first.Project != 1 || len(first.Repos) != 1 || first.Repos[0] != "acme/api" || first.Columns["Ready"] != keptCols["Ready"] || first.Columns["To Do"] != "Todo" {
		t.Fatalf("kept Board %+v", first)
	}
	if second.Owner != "acme" || second.Project != 2 || len(second.Repos) != 1 || second.Repos[0] != "acme/web" || second.Columns["Ready"] == "" {
		t.Fatalf("new Board %+v", second)
	}
	if len(c.Body.Repos) != 2 || c.Body.Repos[0].FullName != "acme/api" || c.Body.Repos[0].Stack != "go" || c.Body.Repos[1].FullName != "acme/web" || c.Body.Repos[1].Stack != "javascript" {
		t.Fatalf("squad repos %+v", c.Body.Repos)
	}
}

func TestInitNewBoardWithNoReposWarns(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.mustInit("", "--non-interactive", "--update-board", "acme/2")
	if !strings.Contains(w.out.String(), "[WARN] repos: none are monitored yet; add some with --repos") {
		t.Fatalf("missing warning:\n%s", w.out)
	}
	c := w.hubConfig()
	if len(c.Body.Boards) != 2 || len(c.Body.Boards[1].Repos) != 0 || len(c.Body.Repos) != 1 || c.Body.Repos[0].FullName != "acme/api" {
		t.Fatalf("%+v", c.Body)
	}
}

func TestInitStackMismatchChangesNothing(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.gh.ResetCounts()
	code := w.init("", "--non-interactive", "--update-board", "acme/2", "--repos", "acme/api:javascript")
	if code != 1 || !strings.Contains(w.errb.String(), "repo acme/api is stored with stack go, not javascript") {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	if w.hubConfig().Version != 2 || w.gh.Mutations != 0 {
		t.Fatalf("version %d mutations %d", w.hubConfig().Version, w.gh.Mutations)
	}
}

func TestInitShape2UpdatesOneBoard(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.mustInit("", "--non-interactive", "--update-board", "acme/2", "--repos", "acme/web:javascript")
	kept := w.hubConfig().Body.Boards[0]

	w.gh.Lock()
	var onlySecond []*githubtest.Project
	for _, p := range w.gh.Projects {
		if p.Number == 2 {
			onlySecond = append(onlySecond, p)
		}
	}
	w.gh.Projects = onlySecond
	w.gh.Unlock()
	w.gh.ResetCounts()

	// A case-only difference is the same Board and the same repo.
	w.mustInit("", "--non-interactive", "--update-board", "Acme/2", "--repos", "Acme/Web:javascript,acme/api:go")
	c := w.hubConfig()
	if c.Body.Board != nil || len(c.Body.Boards) != 2 {
		t.Fatalf("%+v", c.Body)
	}
	if c.Body.Boards[0].Owner != kept.Owner || c.Body.Boards[0].Project != 1 || len(c.Body.Boards[0].Repos) != 1 || c.Body.Boards[0].Repos[0] != "acme/api" {
		t.Fatalf("the other Board changed: %+v", c.Body.Boards[0])
	}
	if c.Body.Boards[1].Owner != "acme" || c.Body.Boards[1].Project != 2 {
		t.Fatalf("spelling rewritten: %+v", c.Body.Boards[1])
	}
	if len(c.Body.Boards[1].Repos) != 2 || c.Body.Boards[1].Repos[0] != "acme/web" || c.Body.Boards[1].Repos[1] != "acme/api" {
		t.Fatalf("attachment %+v", c.Body.Boards[1].Repos)
	}
	if !strings.Contains(w.out.String(), "[unchanged] Board acme/2 columns") {
		t.Fatalf("column line:\n%s", w.out)
	}

	w.mustInit("", "--non-interactive", "--update-board", "acme/2", "--repos=")
	c = w.hubConfig()
	if len(c.Body.Boards[1].Repos) != 0 || len(c.Body.Boards[0].Repos) != 1 {
		t.Fatalf("clearing one Board: %+v", c.Body.Boards)
	}
	if len(c.Body.Repos) != 1 || c.Body.Repos[0].FullName != "acme/api" || c.Body.Repos[0].Stack != "go" {
		t.Fatalf("web left the squad list: %+v", c.Body.Repos)
	}
}

func TestInitShape2RejectsWholeConfigFlags(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.mustInit("", "--non-interactive", "--update-board", "acme/2", "--repos", "acme/web:javascript")
	version := w.hubConfig().Version
	w.gh.ResetCounts()

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--non-interactive", "--board", "acme/1"}, "the config stores boards; pass --update-board owner/number"},
		{[]string{"--non-interactive", "--repos", "acme/api:go"}, "--repos replaces one Board's repos; pass --update-board owner/number"},
		{[]string{"--non-interactive", "--update-board=", "--agents", "implementation-go"}, "--update-board requires owner/number"},
		{[]string{"--non-interactive", "--update-board=  ", "--agents", "implementation-go"}, "--update-board requires owner/number"},
	}
	for _, tc := range cases {
		code := w.init("", tc.args...)
		if code != 2 || !strings.Contains(w.errb.String(), tc.want) {
			t.Errorf("%v: exit %d\n%s", tc.args, code, w.errb)
		}
	}
	if w.hubConfig().Version != version || w.gh.Mutations != 0 {
		t.Fatalf("version %d mutations %d", w.hubConfig().Version, w.gh.Mutations)
	}
}

func TestInitUpdateBoardUsage(t *testing.T) {
	w := newInitWorld(t)
	if code := w.init("", "--update-board", "acme/1", "--update-board", "acme/2"); code != 2 || !strings.Contains(w.errb.String(), "--update-board may be passed only once") {
		t.Fatalf("twice: %d %s", code, w.errb)
	}
	if code := w.init("", "--board", "acme/1", "--update-board", "acme/2"); code != 2 || !strings.Contains(w.errb.String(), "--update-board cannot be combined with --board") {
		t.Fatalf("combined: %d %s", code, w.errb)
	}
	w.assertNothingInstalled()
}

func TestInitShape2CanChangeAgentsWithoutCallingProjects(t *testing.T) {
	w := newInitWorld(t)
	w.mustInit(initToken+"\n", baseArgs...)
	w.addSecondProject()
	w.mustInit("", "--non-interactive", "--update-board", "acme/2", "--repos", "acme/web:javascript")
	w.gh.Lock()
	w.gh.Projects = nil
	w.gh.Unlock()
	w.gh.ResetCounts()
	w.mustInit("", "--non-interactive", "--agents", "implementation-go,reviewer-go", "--interval", "12")
	if w.gh.Mutations != 0 {
		t.Fatal("a squad-wide edit called GitHub")
	}
	c := w.hubConfig()
	if !c.Body.AgentEnabled("reviewer-go") || len(c.Body.Boards) != 2 {
		t.Fatalf("%+v", c.Body)
	}
}
