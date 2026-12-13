package runner

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func TestParentsReadyOnlyWhenEveryChildIsDone(t *testing.T) {
	cols := map[string]string{"In Progress": "In Progress", "In Review": "In Review", "Done": "Done"}
	items := []github.Item{
		{Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN", Status: "In Progress"},
		{Type: "ISSUE", Repo: "acme/api", Number: 2, State: "CLOSED", Status: "Done", Parent: "Acme/API#1"},
		{Type: "ISSUE", Repo: "acme/api", Number: 3, State: "OPEN", Status: "In Progress"},
		{Type: "ISSUE", Repo: "acme/api", Number: 4, State: "OPEN", Status: "In Review", Parent: "acme/api#3"},
		{Type: "ISSUE", Repo: "acme/api", Number: 5, State: "OPEN", Status: "In Progress"},
	}
	ready := parentsReady(items, cols)
	if !ready["acme/api#1"] || ready["acme/api#3"] || ready["acme/api#5"] {
		t.Fatalf("%v", ready)
	}
}

func TestAdvanceProjectFollowsPullRequests(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prs   []githubtest.PR
		want  string
		moved bool
	}{
		{name: "every pull request merged", prs: []githubtest.PR{{Number: 9, State: "MERGED"}}, want: "Done", moved: true},
		{name: "an open pull request", prs: []githubtest.PR{{Number: 9, State: "OPEN"}}, want: "In Review", moved: false},
		{name: "closed without merging", prs: []githubtest.PR{{Number: 9, State: "CLOSED"}}, want: "In Review", moved: false},
		{name: "one merged and one still open", prs: []githubtest.PR{{Number: 9, State: "MERGED"}, {Number: 10, State: "OPEN"}}, want: "In Review", moved: false},
		{name: "one merged and one closed without merging", prs: []githubtest.PR{{Number: 9, State: "MERGED"}, {Number: 10, State: "CLOSED"}}, want: "In Review", moved: false},
		{name: "merged on a fork", prs: []githubtest.PR{{Number: 9, State: "MERGED", HeadRepo: "fork/api"}}, want: "In Review", moved: false},
		{name: "merged here and closed on a fork", prs: []githubtest.PR{{Number: 9, State: "MERGED"}, {Number: 10, State: "CLOSED", HeadRepo: "fork/api"}}, want: "Done", moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, out := advanceChild(t, tc.prs)
			if status != tc.want {
				t.Fatalf("column %q, want %q\n%s", status, tc.want, out)
			}
			if tc.moved != strings.Contains(out, "[done] acme/api#2") {
				t.Fatalf("moved=%v\n%s", tc.moved, out)
			}
		})
	}
}

// advanceChild puts parent #1 in In Progress and child #2 in In Review, with
// the given pull requests on the child's squad branch, and runs advanceProject.
// It returns the child's column afterwards and what the Sweep printed.
func advanceChild(t *testing.T, prs []githubtest.PR) (string, string) {
	t.Helper()
	fake := githubtest.New("tok")
	t.Cleanup(fake.Close)
	repo := fake.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	head := BranchFor("acme/api#2")
	for i := range prs {
		prs[i].Head = head
	}
	repo.PRs = prs
	proj := fake.AddProject("acme", 1)
	gh := github.New(secrets.New("tok"), fake.URL(), nil)
	ctx := context.Background()
	p, err := gh.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gh.AddColumns(ctx, p, []string{"In Review"}); err != nil {
		t.Fatal(err)
	}
	p, err = gh.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	fake.AddCard(proj, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "parent", State: "OPEN"}, "In Progress")
	fake.AddCard(proj, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "child", State: "OPEN", Parent: "acme/api#1"}, "In Review")
	items, _, err := gh.ListItems(ctx, p.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	s := &Sweep{Out: &buf, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: map[string]string{
		"In Progress": "In Progress", "In Review": "In Review", "Done": "Done",
	}}}
	s.advanceProject(ctx, gh, &p, cfg, items, []string{"acme/api"})
	moved := false
	for _, it := range items {
		if it.Number == 2 && it.Status == "Done" {
			moved = true
		}
	}
	if moved {
		if ready := parentsReady(items, cfg.Board.Columns); !ready["acme/api#1"] {
			t.Fatalf("parent not ready after the child moved: %v", ready)
		}
	}
	again, _, err := gh.ListItems(ctx, p.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var child, parent string
	for _, it := range again {
		switch it.Number {
		case 1:
			parent = it.Status
		case 2:
			child = it.Status
		}
	}
	if parent != "In Progress" {
		t.Fatalf("parent column %q", parent)
	}
	return child, buf.String()
}

func TestTruncatedBoardDoesNotResumeParents(t *testing.T) {
	cols := map[string]string{"In Progress": "In Progress", "Done": "Done"}
	items := []github.Item{
		{Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN", Status: "In Progress"},
		{Type: "ISSUE", Repo: "acme/api", Number: 2, State: "CLOSED", Status: "Done", Parent: "acme/api#1"},
	}
	cands := []dispatch.Candidate{{Ref: "acme/api#1", Stage: dispatch.StageInProgress}}
	var buf bytes.Buffer
	s := &Sweep{Out: &buf, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), snap: boardSnapshot{truncated: true}}
	s.markResume(cands, items, cols)
	if cands[0].ResumePM || !strings.Contains(buf.String(), "not fully read") {
		t.Fatalf("resume=%v %q", cands[0].ResumePM, buf.String())
	}
	s.snap.truncated = false
	s.markResume(cands, items, cols)
	if !cands[0].ResumePM {
		t.Fatal("a complete Board did not hand the parent back")
	}
}
