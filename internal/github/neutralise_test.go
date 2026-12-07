package github_test

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

const zwsp = "​"

func TestNeutraliseStopsHTMLImagesToo(t *testing.T) {
	for _, in := range []string{
		`<img src="https://evil.test/?q=secret">`,
		`<IMG SRC=https://evil.test/x>`,
		"<picture><source srcset=\"https://evil.test/x\"></picture>",
		`<video src="https://evil.test/v"></video>`,
	} {
		got := github.Neutralise("see " + in)
		low := strings.ToLower(got)
		for _, bad := range []string{"<img", "<picture", "<source", "<video"} {
			if strings.Contains(low, bad) {
				t.Errorf("%q still has %s: %q", in, bad, got)
			}
		}
	}
	if got := github.Neutralise("Foo<T> and a < b"); got != "Foo<T> and a < b" {
		t.Errorf("ordinary angle brackets changed: %q", got)
	}
}

func TestNeutraliseLeavesCodeAlone(t *testing.T) {
	for _, in := range []string{
		"use `@Override` and `git@github.com:acme/x.git` here",
		"``a ` @tick``",
		"```go\n@pytest.fixture\nx := \"user@host\"\n![not an image](x)\n```\n",
		"~~~\n@decorator\n~~~\n",
		"- accept `![alt](u)` as text\n",
	} {
		if got := github.Neutralise(in); got != in {
			t.Errorf("code was altered:\n in %q\nout %q", in, got)
		}
	}
	// Text next to code is still neutralised.
	got := github.Neutralise("ping @bob about `@Override` ![x](u)")
	if !strings.Contains(got, "@"+zwsp+"bob") || !strings.Contains(got, "`@Override`") || strings.Contains(got, "![") {
		t.Errorf("%q", got)
	}
}

func TestNeutraliseIsConservativeWhereCodeIsDoubtful(t *testing.T) {
	for _, in := range []string{
		"```\n@unclosed fence\n",                           // GitHub may treat it as code, we do not
		"a `lone backtick @bob",                            // an unmatched run is literal text
		"`one` and ``two` @bob",                            // run lengths must match
		"`a\n\nb` @bob",                                    // a span does not cross a paragraph
		"<div>\n`@bob`\n</div>",                            // raw HTML: backticks may mean nothing
		"<pre>\n\n```\n<img src=https://evil.test>\n```\n", // an HTML block may swallow the fence
	} {
		got := github.Neutralise(in)
		if strings.Contains(got, "@bob") || strings.Contains(got, "@unclosed") || strings.Contains(strings.ToLower(got), "<img") {
			t.Errorf("not neutralised: %q -> %q", in, got)
		}
	}
}

// What the Runner posts is read back raw by the next Agent. Code in an Agent's
// finding must survive the round trip unchanged.
func TestCodeSurvivesTheRoundTripThroughAComment(t *testing.T) {
	_, c, _, repo := boardWithRepo(t)
	repo.Issues = []githubtest.Issue{{Number: 1, Title: "T"}}
	finding := "Add `@pytest.fixture` to the helper and clone `git@github.com:acme/api.git`\n```java\n@Override\npublic void f() {}\n```"
	if err := c.Comment(ctx, "acme/api", 1, "<!-- squad:v1 agent=po kind=ask -->\n\n"+finding); err != nil {
		t.Fatal(err)
	}
	got, err := c.IssueComments(ctx, "acme/api", 1, "squad-bot")
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Body, finding) || strings.Contains(got[0].Body, zwsp) {
		t.Fatalf("%q %v", got, err)
	}
}

func TestBoardItemsCarryTheirIssueAuthor(t *testing.T) {
	f, c, p, repo := boardWithRepo(t)
	repo.Issues = []githubtest.Issue{{Number: 1, Title: "a", Author: "mallory", Association: "NONE"}, {Number: 2, Title: "b"}}
	f.AddCard(f.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "a", State: "OPEN"}, "")
	f.AddCard(f.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "b", State: "OPEN"}, "")
	items, _, err := c.ListItems(ctx, p.ID, 10)
	if err != nil || len(items) != 2 {
		t.Fatalf("%+v %v", items, err)
	}
	if items[0].AuthorTrusted("squad-bot") || !items[1].AuthorTrusted("squad-bot") || items[0].Author != "mallory" {
		t.Fatalf("%+v", items)
	}
}
