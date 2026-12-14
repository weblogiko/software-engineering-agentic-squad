package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func addProjectColumns(t *testing.T, w *world, owner string, n int) *githubtest.Project {
	t.Helper()
	p := w.gh.AddProject(owner, n)
	c := github.New(secrets.New(ghToken), w.gh.URL(), nil)
	proj, err := c.FindProject(context.Background(), owner, n)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddColumns(context.Background(), proj, []string{"Refining", "Ready", "In Review", "Needs Human"}); err != nil {
		t.Fatal(err)
	}
	return p
}

func shape2(t *testing.T, w *world, second *githubtest.Project, repos []api.RepoRef, attach ...[]string) {
	t.Helper()
	w.gh.AddRepo("acme/web", githubtest.Protection{Mode: "classic", Conversation: true})
	w.setHubConfig(func(c *api.ConfigBody) {
		cols := c.Board.Columns
		c.Board = nil
		c.Repos = repos
		c.Boards = []api.BoardEntry{
			{Kind: api.BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: cols, Repos: attach[0]},
			{Kind: api.BoardKindGitHubProjects, Owner: second.Owner, Project: second.Number, Columns: cols, Repos: attach[1]},
		}
	})
}

func TestSweepShape2NamesEveryBoard(t *testing.T) {
	w := newWorld(t)
	second := addProjectColumns(t, w, "acme", 2)
	w.gh.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "A", State: "OPEN"}, "Todo")
	w.gh.AddCard(second, githubtest.Card{Type: "ISSUE", Repo: "acme/web", Number: 2, Title: "B", State: "OPEN"}, "Ready")
	shape2(t, w,
		second,
		[]api.RepoRef{{FullName: "acme/api", Stack: "go"}, {FullName: "acme/web", Stack: "javascript"}},
		[]string{"acme/api"},
		[]string{"acme/web"},
	)
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	out := w.out.String()
	for _, want := range []string{"[OK] board acme/1: project", "[OK] board acme/1: columns", "[OK] board acme/2: columns", "acme/1:", "acme/2:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[OK] board: columns") || strings.Contains(out, "[OK] board: project") {
		t.Fatalf("shape 2 used the single-Board check names:\n%s", out)
	}
}

func TestSweepShape1KeepsItsCheckNames(t *testing.T) {
	w := newWorld(t)
	if code := w.sweep(); code != 0 {
		t.Fatalf("%d\n%s", code, w.out)
	}
	out := w.out.String()
	if !strings.Contains(out, "[OK] board: project") || !strings.Contains(out, "[OK] board: columns") || strings.Contains(out, "acme/1:") {
		t.Fatalf("shape 1 summary changed:\n%s", out)
	}
}

func TestSweepOneUnreadableBoardStopsTheSweep(t *testing.T) {
	w := newWorld(t)
	w.setHubConfig(func(c *api.ConfigBody) {
		cols := c.Board.Columns
		c.Board = nil
		c.Boards = []api.BoardEntry{
			{Kind: api.BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: cols, Repos: []string{"acme/api"}},
			{Kind: api.BoardKindGitHubProjects, Owner: "acme", Project: 9, Columns: cols, Repos: []string{}},
		}
	})
	if code := w.sweep(); code != 1 {
		t.Fatalf("exit %d\n%s", code, w.out)
	}
	out := w.out.String()
	if !strings.Contains(out, "[OK] board acme/1: project") || !strings.Contains(out, "[FAIL] board acme/9: project") {
		t.Fatalf("both Boards must be checked:\n%s", out)
	}
	if strings.Contains(out, "Fetched") || strings.Contains(out, "repo acme/api") {
		t.Fatalf("fetch and repo checks must wait until every Board can be read:\n%s", out)
	}
	if w.lastSweepStatus() != "failed" {
		t.Fatal("the Sweep must be recorded as failed")
	}
}

func TestSweepNeedsHumanOnTwoBoardsIsReportedOnce(t *testing.T) {
	w := newWorld(t)
	second := addProjectColumns(t, w, "acme", 2)
	card := githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 4, Title: "stuck", State: "OPEN"}
	w.gh.AddCard(w.project, card, "Needs Human")
	w.gh.AddCard(second, card, "Needs Human")
	shape2(t, w,
		second,
		[]api.RepoRef{{FullName: "acme/api", Stack: "go"}},
		[]string{"acme/api"},
		[]string{"acme/api"},
	)
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if n := strings.Count(w.out.String(), "[needs-human] acme/api#4:"); n != 1 {
		t.Fatalf("reported %d times:\n%s", n, w.out)
	}
	if got := w.rows(`SELECT count(*) FROM events WHERE kind = 'ticket.needs-human' AND ticket = 'acme/api#4'`); got[0] != "1" {
		t.Fatalf("events %v", got)
	}
}

func TestSweepLegacyBoardReposFallsBackToTheCache(t *testing.T) {
	w := newWorld(t)
	if code := w.sweep(); code != 0 {
		t.Fatalf("first: %d\n%s", code, w.out)
	}
	db, err := sql.Open("sqlite", "file:"+w.paths.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var raw string
	if err := db.QueryRow(`SELECT body FROM config_versions WHERE active = 1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	board, _ := body["board"].(map[string]any)
	if board == nil {
		t.Fatalf("no board in %s", raw)
	}
	board["repos"] = []any{"acme/api"}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE config_versions SET body = ? WHERE active = 1`, string(encoded)); err != nil {
		t.Fatal(err)
	}
	if code := w.sweep(); code != 0 {
		t.Fatalf("fallback: %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "using the last valid configuration") || !strings.Contains(w.out.String(), "[WARN] config: valid") {
		t.Fatalf("no fallback notice:\n%s", w.out)
	}
}
