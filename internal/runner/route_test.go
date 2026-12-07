package runner

import (
	"context"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

func TestRoutePRReadsGitHubAndRoutes(t *testing.T) {
	f := githubtest.New("tok")
	defer f.Close()
	gh := github.New(secrets.New("tok"), f.URL(), nil)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	push := "<!-- squad:v1 agent=implementation kind=push round=1 sha=abc -->\nDone."
	pushed := []githubtest.Comment{{Author: "squad-bot", Body: push, At: "2026-12-06T10:00:00Z"}}
	r.PRs = []githubtest.PR{
		{Number: 1, HeadSHA: "abc", Rollup: "SUCCESS", Comments: pushed},
		{Number: 2, HeadSHA: "abc", Rollup: "SUCCESS", Comments: pushed,
			Reviews: []githubtest.Comment{{Author: "alice", Body: "please rename x", At: "2026-12-06T11:00:00Z"}}},
		{Number: 3, HeadSHA: "abc", Rollup: "PENDING", Comments: pushed},
		{Number: 4, Closed: true},
		{Number: 5, MoreComments: true},
		{Number: 6, HeadSHA: "abc", Rollup: "SUCCESS", Comments: pushed},
	}
	for _, tt := range []struct {
		pr         int
		needsHuman bool
		want       string
	}{
		{1, false, trail.ActReviewer},
		{2, false, trail.ActImplementation}, // a human review comment after the push
		{3, false, trail.ActWait},
		{4, false, trail.ActNone},
		{5, false, trail.ActNeedsHuman},
		{6, true, trail.ActNone},
	} {
		d, err := RoutePR(context.Background(), gh, "squad-bot", "acme/api", tt.pr, tt.needsHuman)
		if err != nil || d.Action != tt.want {
			t.Errorf("PR %d: %+v %v, want %s", tt.pr, d, err, tt.want)
		}
	}
	if _, err := RoutePR(context.Background(), gh, "squad-bot", "acme/api", 99, false); err == nil {
		t.Error("a missing PR should be an error")
	}
	if f.Mutations != 0 {
		t.Errorf("routing must only read, got %d mutations", f.Mutations)
	}
}
