package github

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Comment is a PR comment, a review summary, an inline review comment or a
// comment on an issue. Text is untrusted.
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

// Authorised is the rule for whose words the squad takes into account at all:
// the Runner's own login (self) and anyone Trusted. Everything else is
// discarded where it is read, before it can influence routing, waiting,
// hand-off counts, prompts or spend. The reads in this package apply it, so
// callers never see a stranger's comment (IssueThreadFull is the one labelled
// exception, used only as context).
func (c Comment) Authorised(self string) bool { return authorised(self, c.Author, c.Association) }

func authorised(self, login, association string) bool {
	return TrustedAssociation(association) || (self != "" && strings.EqualFold(login, self))
}

// TrustedAssociation is the rule behind Comment.Trusted and Issue.AuthorTrusted.
func TrustedAssociation(a string) bool {
	switch a {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return false
}

// The window every read of a conversation uses: the newest TrustedWindow
// comments by authorised authors. Strangers' comments are filtered out while
// paging backwards, so a flood of them cannot push anything out of view. The
// walk is bounded, so a flood costs at most maxPages requests per
// conversation; if the bound is hit first, what was found is used.
const (
	TrustedWindow = 30
	pageSize      = 100
	maxPages      = 10
)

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
// oldest first, and are the newest TrustedWindow comments by authorised
// authors (see Comment.Authorised).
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

type gqlAuthor = *struct {
	Login string `json:"login"`
}

// gqlComment is one node of a comments or reviews connection. A review has
// submittedAt where a comment has createdAt.
type gqlComment struct {
	Author      gqlAuthor `json:"author"`
	Association string    `json:"authorAssociation"`
	Body        string    `json:"body"`
	CreatedAt   time.Time `json:"createdAt"`
	SubmittedAt time.Time `json:"submittedAt"`
}

func (n gqlComment) comment() Comment {
	login := "" // a deleted account
	if n.Author != nil {
		login = n.Author.Login
	}
	at := n.CreatedAt
	if !n.SubmittedAt.IsZero() {
		at = n.SubmittedAt
	}
	return Comment{Author: login, Association: n.Association, Body: n.Body, At: at}
}

type gqlPage struct {
	HasPreviousPage bool   `json:"hasPreviousPage"`
	StartCursor     string `json:"startCursor"`
}

type gqlComments struct {
	PageInfo gqlPage      `json:"pageInfo"`
	Nodes    []gqlComment `json:"nodes"`
}

type gqlThreads struct {
	PageInfo gqlPage `json:"pageInfo"`
	Nodes    []struct {
		Comments struct {
			Nodes []gqlComment `json:"nodes"`
		} `json:"comments"`
	} `json:"nodes"`
}

func (t gqlThreads) flat() []gqlComment {
	var out []gqlComment
	for _, th := range t.Nodes {
		out = append(out, th.Comments.Nodes...)
	}
	return out
}

// prConns is the part of a pull request the paging queries return.
type prConns struct {
	Comments      *gqlComments `json:"comments"`
	Reviews       *gqlComments `json:"reviews"`
	ReviewThreads *gqlThreads  `json:"reviewThreads"`
}

const commentFields = `author { login } authorAssociation body createdAt`
const reviewFields = `author { login } authorAssociation body submittedAt`

const prDetailQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      state isDraft headRefOid body
      comments(last: 100) { pageInfo { hasPreviousPage startCursor } nodes { ` + commentFields + ` } }
      reviews(last: 100) { pageInfo { hasPreviousPage startCursor } nodes { ` + reviewFields + ` } }
      reviewThreads(last: 100) {
        pageInfo { hasPreviousPage startCursor }
        nodes { comments(last: 100) { nodes { ` + commentFields + ` } } }
      }
      commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
    }
  }
}`

// The paging queries are named so that tests can tell them apart.
const prCommentsBeforeQuery = `query PRCommentsBefore($owner: String!, $name: String!, $number: Int!, $before: String!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) {
    comments(last: 100, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { ` + commentFields + ` } }
  } }
}`

const prReviewsBeforeQuery = `query PRReviewsBefore($owner: String!, $name: String!, $number: Int!, $before: String!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) {
    reviews(last: 100, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { ` + reviewFields + ` } }
  } }
}`

const prThreadsBeforeQuery = `query PRThreadsBefore($owner: String!, $name: String!, $number: Int!, $before: String!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) {
    reviewThreads(last: 100, before: $before) {
      pageInfo { hasPreviousPage startCursor }
      nodes { comments(last: 100) { nodes { ` + commentFields + ` } } }
    }
  } }
}`

// walkBack collects the authorised comments of one connection, newest page
// first, until it holds TrustedWindow of them, the connection has no earlier
// page, or maxPages pages were read. first is the newest page. The result is
// in the connection's own order, oldest first: each earlier page is put in
// front of what was gathered.
func walkBack(self string, skipEmpty bool, first []gqlComment, page gqlPage, more func(before string) ([]gqlComment, gqlPage, error)) ([]Comment, error) {
	var got []Comment
	add := func(nodes []gqlComment) {
		var page []Comment
		for _, n := range nodes {
			c := n.comment()
			if !c.Authorised(self) || (skipEmpty && strings.TrimSpace(c.Body) == "") {
				continue
			}
			page = append(page, c)
		}
		got = append(page, got...)
	}
	add(first)
	for pages := 1; len(got) < TrustedWindow && page.HasPreviousPage && pages < maxPages; pages++ {
		nodes, p, err := more(page.StartCursor)
		if err != nil {
			return nil, err
		}
		add(nodes)
		page = p
	}
	return got, nil
}

// PRDetail reads one pull request: its head, its checks and the newest
// TrustedWindow authorised comments of its trail. self is the Runner's own
// login. Comments by anyone else are discarded here (decision on trust: no
// stranger's words are taken into account), and the conversation, the review
// summaries and the inline threads are each paged backwards until enough
// authorised comments are found, so strangers cannot hide the trail.
func (c *Client) PRDetail(ctx context.Context, full string, number int, self string) (PRDetail, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok {
		return PRDetail{}, fmt.Errorf("github: bad repo name %q", full)
	}
	var d struct {
		Repository *struct {
			PullRequest *struct {
				prConns
				State      string `json:"state"`
				IsDraft    bool   `json:"isDraft"`
				HeadRefOid string `json:"headRefOid"`
				Body       string `json:"body"`
				Commits    struct {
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
	out := PRDetail{Number: number, Draft: pr.IsDraft, Open: pr.State == "OPEN", HeadSHA: pr.HeadRefOid, Body: pr.Body}

	pageVars := func(before string) map[string]any {
		return map[string]any{"owner": owner, "name": name, "number": number, "before": before}
	}
	fetch := func(query string, pick func(prConns) ([]gqlComment, gqlPage)) func(string) ([]gqlComment, gqlPage, error) {
		return func(before string) ([]gqlComment, gqlPage, error) {
			var r struct {
				Repository *struct {
					PullRequest *prConns `json:"pullRequest"`
				} `json:"repository"`
			}
			if err := c.graphql(ctx, query, pageVars(before), &r); err != nil {
				return nil, gqlPage{}, err
			}
			if r.Repository == nil || r.Repository.PullRequest == nil {
				return nil, gqlPage{}, ErrNotFound
			}
			nodes, p := pick(*r.Repository.PullRequest)
			return nodes, p, nil
		}
	}
	var all []Comment
	if pr.Comments != nil {
		got, err := walkBack(self, false, pr.Comments.Nodes, pr.Comments.PageInfo, fetch(prCommentsBeforeQuery, func(p prConns) ([]gqlComment, gqlPage) {
			if p.Comments == nil {
				return nil, gqlPage{}
			}
			return p.Comments.Nodes, p.Comments.PageInfo
		}))
		if err != nil {
			return PRDetail{}, err
		}
		all = append(all, got...)
	}
	if pr.Reviews != nil {
		// An approval with no text carries nothing to read.
		got, err := walkBack(self, true, pr.Reviews.Nodes, pr.Reviews.PageInfo, fetch(prReviewsBeforeQuery, func(p prConns) ([]gqlComment, gqlPage) {
			if p.Reviews == nil {
				return nil, gqlPage{}
			}
			return p.Reviews.Nodes, p.Reviews.PageInfo
		}))
		if err != nil {
			return PRDetail{}, err
		}
		all = append(all, got...)
	}
	if pr.ReviewThreads != nil {
		got, err := walkBack(self, false, pr.ReviewThreads.flat(), pr.ReviewThreads.PageInfo, fetch(prThreadsBeforeQuery, func(p prConns) ([]gqlComment, gqlPage) {
			if p.ReviewThreads == nil {
				return nil, gqlPage{}
			}
			return p.ReviewThreads.flat(), p.ReviewThreads.PageInfo
		}))
		if err != nil {
			return PRDetail{}, err
		}
		all = append(all, got...)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].At.Before(all[j].At) })
	if len(all) > TrustedWindow {
		all = all[len(all)-TrustedWindow:]
	}
	out.Comments = all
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
