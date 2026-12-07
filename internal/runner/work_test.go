package runner

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

func TestTicketOfTrustsOnlyTheRunnersOwnPRsOnTheirOwnBranch(t *testing.T) {
	good := github.PR{Author: "Squad-Bot", HeadRef: "squad/acme-api-12"}
	d := github.PRDetail{Body: "Implements acme/api#12.\n\nmore"}
	if tk, n, ok := ticketOf(good, d, "squad-bot", "acme/api"); !ok || n != 12 || tk.Key != "acme/api#12" {
		t.Fatalf("%+v %d %v", tk, n, ok)
	}
	for name, c := range map[string]struct {
		pr   github.PR
		body string
		repo string
	}{
		"someone else's PR":  {github.PR{Author: "mallory", HeadRef: "squad/acme-api-12"}, "Implements acme/api#12.", "acme/api"},
		"not a squad branch": {github.PR{Author: "squad-bot", HeadRef: "feat/x"}, "Implements acme/api#12.", "acme/api"},
		"branch/ticket skew": {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-99"}, "Implements acme/api#12.", "acme/api"},
		"other repo ticket":  {github.PR{Author: "squad-bot", HeadRef: "squad/evil-repo-1"}, "Implements evil/repo#1.", "acme/api"},
		"no claim":           {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-12"}, "just a PR", "acme/api"},
		"claim not at start": {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-12"}, "see Implements acme/api#12.", "acme/api"},
	} {
		if _, _, ok := ticketOf(c.pr, github.PRDetail{Body: c.body}, "squad-bot", c.repo); ok {
			t.Errorf("%s: trusted", name)
		}
	}
}

func TestFeedbackIsEverythingAfterTheLastPush(t *testing.T) {
	c := func(a, b string) github.Comment { return github.Comment{Author: a, Body: b} }
	d := github.PRDetail{Comments: []github.Comment{
		c("squad-bot", "<!-- squad:v1 agent=implementation kind=push round=1 -->\nold"),
		c("bob", "stale remark"),
		c("squad-bot", "<!-- squad:v1 agent=implementation kind=push round=2 -->\nnewer push"),
		c("squad-bot", "<!-- squad:v1 agent=reviewer kind=verdict verdict=changes_requested round=2 -->\n- add a test"),
		c("alice", "also rename it"),
	}}
	got := feedbackFor(d, "squad-bot", trail.CIGreen)
	if strings.Contains(got, "stale remark") || !strings.Contains(got, "From the reviewer (round 2)") || !strings.Contains(got, "add a test") || !strings.Contains(got, "From alice:") {
		t.Fatal(got)
	}
	if got := feedbackFor(github.PRDetail{Comments: d.Comments[:1]}, "squad-bot", trail.CIFailed); !strings.HasPrefix(got, "CI is failing") {
		t.Fatalf("CI failure not reported: %q", got)
	}
	long := github.PRDetail{Comments: []github.Comment{c("bob", strings.Repeat("x", 50000))}}
	if got := feedbackFor(long, "squad-bot", trail.CIGreen); len(got) > maxFeedback+20 {
		t.Fatalf("feedback not bounded: %d", len(got))
	}
}
