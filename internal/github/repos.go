package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// RepoInfo is what pre-flight needs to know about a repository.
type RepoInfo struct {
	FullName      string
	DefaultBranch string
	Private       bool
	Archived      bool
	CanPush       bool
	CanAdmin      bool
}

// Repo calls GET /repos/{owner}/{name}.
func (c *Client) Repo(ctx context.Context, full string) (RepoInfo, error) {
	resp, raw, err := c.do(ctx, "GET", "/repos/"+full, nil)
	if err != nil {
		return RepoInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return RepoInfo{}, c.apiError(resp, raw)
	}
	var r struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
		Archived      bool   `json:"archived"`
		Permissions   struct {
			Push  bool `json:"push"`
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return RepoInfo{}, fmt.Errorf("github: bad repo response: %w", err)
	}
	return RepoInfo{FullName: r.FullName, DefaultBranch: r.DefaultBranch, Private: r.Private, Archived: r.Archived,
		CanPush: r.Permissions.Push, CanAdmin: r.Permissions.Admin}, nil
}

// Protection states.
const (
	Protected    = "protected"
	Unprotected  = "unprotected"
	Unverifiable = "unverifiable"
)

// Protection is the verdict on a branch's protection (ADR 0002).
type Protection struct {
	State string
	// ConversationResolution is true when merging requires resolved
	// conversations, which ADR 0002 demands.
	ConversationResolution bool
	Detail                 string
}

// BranchProtection checks classic branch protection first and then rulesets.
// A 403 ("upgrade to Pro", or no admin right) is Unverifiable, not an error:
// pre-flight blocks such a repo unless the user acknowledged it on the host.
func (c *Client) BranchProtection(ctx context.Context, full, branch string) (Protection, error) {
	resp, raw, err := c.do(ctx, "GET", "/repos/"+full+"/branches/"+branch+"/protection", nil)
	if err != nil {
		return Protection{}, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var p struct {
			Conv struct {
				Enabled bool `json:"enabled"`
			} `json:"required_conversation_resolution"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return Protection{}, fmt.Errorf("github: bad protection response: %w", err)
		}
		return Protection{State: Protected, ConversationResolution: p.Conv.Enabled, Detail: "branch protection rule"}, nil
	case http.StatusForbidden:
		return Protection{State: Unverifiable, Detail: c.apiError(resp, raw).Error()}, nil
	case http.StatusNotFound:
		// Not classically protected; a ruleset may still protect it.
	default:
		return Protection{}, c.apiError(resp, raw)
	}

	resp, raw, err = c.do(ctx, "GET", "/repos/"+full+"/rules/branches/"+branch, nil)
	if err != nil {
		return Protection{}, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Threads bool `json:"required_review_thread_resolution"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(raw, &rules); err != nil {
			return Protection{}, fmt.Errorf("github: bad rules response: %w", err)
		}
		out := Protection{State: Unprotected, Detail: "no branch protection rule or ruleset applies"}
		for _, r := range rules {
			if r.Type == "pull_request" {
				out = Protection{State: Protected, ConversationResolution: r.Parameters.Threads, Detail: "ruleset"}
			}
		}
		if out.State == Unprotected && len(rules) > 0 {
			out.Detail = "rulesets apply but none requires a pull request"
		}
		return out, nil
	case http.StatusForbidden:
		return Protection{State: Unverifiable, Detail: c.apiError(resp, raw).Error()}, nil
	case http.StatusNotFound:
		return Protection{State: Unprotected, Detail: "no branch protection rule"}, nil
	}
	return Protection{}, c.apiError(resp, raw)
}

// PR is an open pull request. Text fields are untrusted.
type PR struct {
	Number         int
	Title          string
	Author         string
	Draft          bool
	UpdatedAt      time.Time
	HeadRef        string
	BaseRef        string
	HeadSHA        string
	ReviewDecision string
}

const prQuery = `query($owner: String!, $name: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 100, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage }
      nodes { number title isDraft updatedAt baseRefName headRefName headRefOid reviewDecision author { login } }
    }
  }
}`

// OpenPRs lists up to 100 open pull requests, most recently updated first.
// The bool reports whether there were more.
func (c *Client) OpenPRs(ctx context.Context, full string) ([]PR, bool, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok {
		return nil, false, fmt.Errorf("github: bad repo name %q", full)
	}
	var d struct {
		Repository *struct {
			PullRequests struct {
				PageInfo struct {
					HasNextPage bool `json:"hasNextPage"`
				} `json:"pageInfo"`
				Nodes []struct {
					Number         int       `json:"number"`
					Title          string    `json:"title"`
					IsDraft        bool      `json:"isDraft"`
					UpdatedAt      time.Time `json:"updatedAt"`
					BaseRefName    string    `json:"baseRefName"`
					HeadRefName    string    `json:"headRefName"`
					HeadRefOid     string    `json:"headRefOid"`
					ReviewDecision string    `json:"reviewDecision"`
					Author         *struct {
						Login string `json:"login"`
					} `json:"author"`
				} `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	}
	if err := c.graphql(ctx, prQuery, map[string]any{"owner": owner, "name": name}, &d); err != nil {
		return nil, false, err
	}
	if d.Repository == nil {
		return nil, false, fmt.Errorf("%w: repository %s", ErrNotFound, full)
	}
	prs := make([]PR, 0, len(d.Repository.PullRequests.Nodes))
	for _, n := range d.Repository.PullRequests.Nodes {
		p := PR{Number: n.Number, Title: n.Title, Draft: n.IsDraft, UpdatedAt: n.UpdatedAt,
			HeadRef: n.HeadRefName, BaseRef: n.BaseRefName, HeadSHA: n.HeadRefOid, ReviewDecision: n.ReviewDecision}
		if n.Author != nil {
			p.Author = n.Author.Login
		}
		prs = append(prs, p)
	}
	return prs, d.Repository.PullRequests.PageInfo.HasNextPage, nil
}

// Comment is a PR comment, a review summary or an inline review comment.
// Text is untrusted.
type Comment struct {
	Author string
	// Association is GitHub's authorAssociation for the author on this repo
	// (OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE...). Empty when GitHub
	// did not say; treat that as untrusted.
	Association string
	Body        string
	At          time.Time
}

// Trusted reports whether GitHub's authorAssociation for the author is OWNER,
// MEMBER or COLLABORATOR. That is all it checks: MEMBER means any member of
// the repo's organisation, which does not imply write access to this repo, and
// COLLABORATOR means an invited collaborator, whatever their permission. The
// rule is deliberately this coarse; it only keeps out the anonymous public
// (NONE, CONTRIBUTOR, FIRST_TIMER...), who can comment on any public repo.
func (c Comment) Trusted() bool { return TrustedAssociation(c.Association) }

// TrustedAssociation is the rule behind Comment.Trusted and Issue.AuthorTrusted.
func TrustedAssociation(a string) bool {
	switch a {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// Checks is the state of the checks on a PR's head commit.
type Checks string

const (
	ChecksNone    Checks = ""        // the repo reports no checks
	ChecksPending Checks = "pending" // expected or running
	ChecksFailed  Checks = "failed"  // failure or error
	ChecksPassed  Checks = "success"
)

// PRDetail is what routing needs to know about one open PR. Comments are
// merged from the conversation, review summaries and inline review comments,
// oldest first.
type PRDetail struct {
	// Body is the PR description. It is untrusted unless the PR was opened by
	// the Runner's own login.
	Body     string
	Number   int
	Draft    bool
	Open     bool
	HeadSHA  string
	Checks   Checks
	Comments []Comment
}

// ErrTooLong means a PR has more comments than one read returns. The caller
// should hand the PR to a human rather than route on a partial trail.
var ErrTooLong = errors.New("github: the PR has too many comments to read in one go")

const prDetailQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      state isDraft headRefOid body
      comments(first: 100) { pageInfo { hasNextPage } nodes { author { login } authorAssociation body createdAt } }
      reviews(first: 100) { pageInfo { hasNextPage } nodes { author { login } authorAssociation body submittedAt } }
      reviewThreads(first: 100) {
        pageInfo { hasNextPage }
        nodes { comments(first: 100) { pageInfo { hasNextPage } nodes { author { login } authorAssociation body createdAt } } }
      }
      commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
    }
  }
}`

// PRDetail reads one pull request: its head, its checks and its whole trail.
func (c *Client) PRDetail(ctx context.Context, full string, number int) (PRDetail, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok {
		return PRDetail{}, fmt.Errorf("github: bad repo name %q", full)
	}
	type author = *struct {
		Login string `json:"login"`
	}
	type page struct {
		PageInfo struct {
			HasNextPage bool `json:"hasNextPage"`
		} `json:"pageInfo"`
	}
	var d struct {
		Repository *struct {
			PullRequest *struct {
				State      string `json:"state"`
				IsDraft    bool   `json:"isDraft"`
				HeadRefOid string `json:"headRefOid"`
				Body       string `json:"body"`
				Comments   struct {
					page
					Nodes []struct {
						Author      author    `json:"author"`
						Association string    `json:"authorAssociation"`
						Body        string    `json:"body"`
						CreatedAt   time.Time `json:"createdAt"`
					} `json:"nodes"`
				} `json:"comments"`
				Reviews struct {
					page
					Nodes []struct {
						Author      author    `json:"author"`
						Association string    `json:"authorAssociation"`
						Body        string    `json:"body"`
						SubmittedAt time.Time `json:"submittedAt"`
					} `json:"nodes"`
				} `json:"reviews"`
				ReviewThreads struct {
					page
					Nodes []struct {
						Comments struct {
							page
							Nodes []struct {
								Author      author    `json:"author"`
								Association string    `json:"authorAssociation"`
								Body        string    `json:"body"`
								CreatedAt   time.Time `json:"createdAt"`
							} `json:"nodes"`
						} `json:"comments"`
					} `json:"nodes"`
				} `json:"reviewThreads"`
				Commits struct {
					Nodes []struct {
						Commit struct {
							StatusCheckRollup *struct {
								State string `json:"state"`
							} `json:"statusCheckRollup"`
						} `json:"commit"`
					} `json:"nodes"`
				} `json:"commits"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	if err := c.graphql(ctx, prDetailQuery, vars, &d); err != nil {
		return PRDetail{}, err
	}
	if d.Repository == nil || d.Repository.PullRequest == nil {
		return PRDetail{}, fmt.Errorf("%w: %s#%d", ErrNotFound, full, number)
	}
	pr := d.Repository.PullRequest
	more := pr.Comments.PageInfo.HasNextPage || pr.Reviews.PageInfo.HasNextPage || pr.ReviewThreads.PageInfo.HasNextPage
	login := func(a author) string {
		if a == nil {
			return "" // a deleted account
		}
		return a.Login
	}
	out := PRDetail{Number: number, Draft: pr.IsDraft, Open: pr.State == "OPEN", HeadSHA: pr.HeadRefOid, Body: pr.Body}
	for _, n := range pr.Comments.Nodes {
		out.Comments = append(out.Comments, Comment{Author: login(n.Author), Association: n.Association, Body: n.Body, At: n.CreatedAt})
	}
	for _, n := range pr.Reviews.Nodes {
		if strings.TrimSpace(n.Body) != "" { // an approval with no text carries nothing to read
			out.Comments = append(out.Comments, Comment{Author: login(n.Author), Association: n.Association, Body: n.Body, At: n.SubmittedAt})
		}
	}
	for _, t := range pr.ReviewThreads.Nodes {
		more = more || t.Comments.PageInfo.HasNextPage
		for _, n := range t.Comments.Nodes {
			out.Comments = append(out.Comments, Comment{Author: login(n.Author), Association: n.Association, Body: n.Body, At: n.CreatedAt})
		}
	}
	if more {
		return out, ErrTooLong
	}
	sort.SliceStable(out.Comments, func(i, j int) bool { return out.Comments[i].At.Before(out.Comments[j].At) })
	if len(pr.Commits.Nodes) > 0 && pr.Commits.Nodes[0].Commit.StatusCheckRollup != nil {
		switch pr.Commits.Nodes[0].Commit.StatusCheckRollup.State {
		case "SUCCESS":
			out.Checks = ChecksPassed
		case "FAILURE", "ERROR":
			out.Checks = ChecksFailed
		default: // PENDING, EXPECTED, or anything new: not green yet
			out.Checks = ChecksPending
		}
	}
	return out, nil
}
