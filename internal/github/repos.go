package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

// PRHead is a pull request found by its head branch. State is OPEN, MERGED
// or CLOSED. HeadRepo is the repository the branch lives in; a fork pull
// request can share the branch name and is not this repo's. Title and body
// are not loaded: this is only the link from a Ticket's branch to the pull
// requests that implement it.
type PRHead struct {
	Number   int
	State    string
	HeadRepo string
}

// maxPRPages bounds the read (pages of 100) so a branch with a huge history
// cannot make every Sweep page forever. Past the bound the caller is told
// the list is incomplete and does not decide.
const maxPRPages = 10

const prsByHeadQuery = `query PRsByHead($owner: String!, $name: String!, $head: String!, $after: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $head, states: [OPEN, MERGED, CLOSED], first: 100, after: $after) {
      pageInfo { hasNextPage endCursor }
      nodes { number state headRepository { nameWithOwner } }
    }
  }
}`

// PRsByHead lists pull requests whose head branch is head, open, merged and
// closed, following pages up to maxPRPages. The bool reports whether a page
// was still unread. A Ticket's squad branch is how an issue is tied to its
// pull requests.
func (c *Client) PRsByHead(ctx context.Context, full, head string) ([]PRHead, bool, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok {
		return nil, false, fmt.Errorf("github: bad repo name %q", full)
	}
	var all []PRHead
	var after any
	for page := 0; page < maxPRPages; page++ {
		var d struct {
			Repository *struct {
				PullRequests struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						Number         int    `json:"number"`
						State          string `json:"state"`
						HeadRepository *struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"headRepository"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := c.graphql(ctx, prsByHeadQuery, map[string]any{
			"owner": owner, "name": name, "head": head, "after": after,
		}, &d); err != nil {
			return nil, false, err
		}
		if d.Repository == nil {
			return nil, false, fmt.Errorf("%w: repository %s", ErrNotFound, full)
		}
		prs := d.Repository.PullRequests
		for _, n := range prs.Nodes {
			h := PRHead{Number: n.Number, State: n.State}
			if n.HeadRepository != nil {
				h.HeadRepo = n.HeadRepository.NameWithOwner
			}
			all = append(all, h)
		}
		if !prs.PageInfo.HasNextPage {
			return all, false, nil
		}
		if prs.PageInfo.EndCursor == "" {
			return all, true, nil
		}
		after = prs.PageInfo.EndCursor
	}
	return all, true, nil
}
