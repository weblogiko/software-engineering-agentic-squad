package runner

import (
	"context"
	"errors"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

// ciFrom maps what GitHub reports onto what routing understands.
func ciFrom(c github.Checks) trail.CI {
	switch c {
	case github.ChecksPassed:
		return trail.CIGreen
	case github.ChecksFailed:
		return trail.CIFailed
	case github.ChecksPending:
		return trail.CIPending
	default:
		return trail.CINone
	}
}

// TrailPR turns a PR read from GitHub into what trail.Route takes.
func TrailPR(d github.PRDetail, needsHuman bool) trail.PR {
	pr := trail.PR{Draft: d.Draft, HeadSHA: d.HeadSHA, CI: ciFrom(d.Checks), NeedsHuman: needsHuman}
	for _, c := range d.Comments {
		pr.Comments = append(pr.Comments, trail.Comment{Author: c.Author, Body: c.Body, At: c.At})
	}
	return pr
}

// RoutePR reads one open PR and decides who acts next on it. self is the
// Runner's GitHub login (Viewer.Login). It only reads. A PR whose trail is too
// long to read in full goes to a human rather than being routed on part of it.
func RoutePR(ctx context.Context, gh *github.Client, self, repo string, number int, needsHuman bool) (trail.Decision, error) {
	d, err := gh.PRDetail(ctx, repo, number)
	switch {
	case errors.Is(err, github.ErrTooLong):
		return trail.Decision{Action: trail.ActNeedsHuman, Reason: "the PR has too many comments to read in full; a human must look"}, nil
	case err != nil:
		return trail.Decision{}, err
	case !d.Open:
		return trail.Decision{Action: trail.ActNone, Reason: "the PR is not open"}, nil
	}
	return trail.Route(TrailPR(d, needsHuman), self), nil
}
