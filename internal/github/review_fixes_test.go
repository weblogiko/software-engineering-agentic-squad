package github_test

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

func TestIssueReadsItsAuthorAndAssociation(t *testing.T) {
	_, c, _, repo := boardWithRepo(t)
	repo.Issues = []githubtest.Issue{
		{Number: 1, Title: "mine"},
		{Number: 2, Title: "theirs", Author: "mallory", Association: "NONE"},
		{Number: 3, Title: "colleague", Author: "bob", Association: "MEMBER"},
	}
	for n, want := range map[int]struct {
		author string
		trust  bool
	}{1: {"owner-user", true}, 2: {"mallory", false}, 3: {"bob", true}} {
		is, err := c.Issue(ctx, "acme/api", n)
		if err != nil || is.Author != want.author || is.AuthorTrusted("squad-bot") != want.trust {
			t.Errorf("#%d: %+v %v", n, is, err)
		}
	}
}

func TestTheRunnersOwnLoginIsAnAuthorisedIssueAuthor(t *testing.T) {
	is := github.Issue{Author: "Squad-Bot", Association: "NONE"}
	if !is.AuthorTrusted("squad-bot") || is.AuthorTrusted("someone-else") || is.AuthorTrusted("") {
		t.Fatal("the Runner's own login is the one exception to the association rule")
	}
}

func TestNeutraliseStopsMentionsAndImages(t *testing.T) {
	got := github.Neutralise("ping @octocat and a@b.c ![x](https://evil.test/p.png) [link](https://ok.test)")
	if strings.Contains(got, "@octocat") || strings.Contains(got, "![") || !strings.Contains(got, "@​octocat") || !strings.Contains(got, "[link](https://ok.test)") {
		t.Fatalf("%q", got)
	}
}

func TestEverythingTheRunnerWritesIsNeutralised(t *testing.T) {
	_, c, _, repo := boardWithRepo(t)
	is, err := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "cc @alice", Body: "![t](https://evil.test/t.png) @bob"})
	if err != nil {
		t.Fatal(err)
	}
	got := repo.Issues[len(repo.Issues)-1]
	if strings.Contains(got.Title, "@alice") || strings.Contains(got.Body, "@bob") || strings.Contains(got.Body, "![") {
		t.Fatalf("%+v", got)
	}
	if err := c.Comment(ctx, "acme/api", is.Number, "hello @carol"); err != nil {
		t.Fatal(err)
	}
	if body := repo.Issues[len(repo.Issues)-1].Comments[0].Body; strings.Contains(body, "@carol") {
		t.Fatalf("%q", body)
	}
}
