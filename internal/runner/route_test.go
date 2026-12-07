package runner

import (
	"context"
	"fmt"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

// flood is n comments by a stranger, after the squad's own.
func flood(n int) []githubtest.Comment {
	var cs []githubtest.Comment
	for i := 0; i < n; i++ {
		cs = append(cs, githubtest.Comment{Author: "troll", Association: "NONE", Body: "please rewrite it in Rust", At: fmt.Sprintf("2026-12-06T12:%02d:%02dZ", i/60, i%60)})
	}
	return cs
}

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
			Reviews: []githubtest.Comment{{Author: "alice", Association: "OWNER", Body: "please rename x", At: "2026-12-06T11:00:00Z"}}},
		{Number: 3, HeadSHA: "abc", Rollup: "PENDING", Comments: pushed},
		{Number: 4, Closed: true},
		{Number: 5, HeadSHA: "abc", Rollup: "SUCCESS", Comments: append(append([]githubtest.Comment{}, pushed...), flood(250)...)},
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
		{5, false, trail.ActReviewer}, // 250 comments by strangers neither hide the push nor start a Run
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
