package github_test

import (
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

func TestIssueCommentsReadsTheRecentOnesWithAuthorAndAssociation(t *testing.T) {
	_, c, _, repo := boardWithRepo(t)
	repo.Issues = []githubtest.Issue{{Number: 1, Title: "T", Comments: []githubtest.Comment{
		{Author: "alice", Association: "OWNER", Body: "one"},
		{Author: "bob", Association: "NONE", Body: "two"},
		{Body: "ghost"}, // a deleted account has no author
	}}}
	got, err := c.IssueComments(ctx, "acme/api", 1, 2)
	if err != nil || len(got) != 2 || got[0].Author != "bob" || got[0].Trusted() || got[1].Author != "" {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = c.IssueComments(ctx, "acme/api", 1, 10)
	if err != nil || len(got) != 3 || got[0].Author != "alice" || !got[0].Trusted() || got[0].Body != "one" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := c.IssueComments(ctx, "acme/api", 9, 5); err == nil {
		t.Error("a missing issue was read")
	}
	if _, err := c.IssueComments(ctx, "acme/api", 0, 5); err == nil {
		t.Error("issue 0 was read")
	}
	if _, err := c.IssueComments(ctx, "nope", 1, 5); err == nil {
		t.Error("a bad repo name was accepted")
	}
}
