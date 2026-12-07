package github

import (
	"context"
	"errors"
	"time"
)

// MaxIssueComments bounds IssueComments: a Ticket's conversation is read for
// its most recent comments only.
const MaxIssueComments = 50

const issueCommentsQuery = `query($owner: String!, $name: String!, $number: Int!, $n: Int!) {
  repository(owner: $owner, name: $name) {
    issue(number: $number) {
      comments(last: $n) { nodes { author { login } authorAssociation body createdAt } }
    }
  }
}`

// IssueComments reads the last n conversation comments of an issue (at most
// MaxIssueComments), oldest first. Authors and associations are GitHub's;
// the text is untrusted.
func (c *Client) IssueComments(ctx context.Context, full string, number, n int) ([]Comment, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return nil, err
	}
	if number < 1 || n < 1 {
		return nil, errors.New("github: reading comments needs an issue number and a count")
	}
	if n > MaxIssueComments {
		n = MaxIssueComments
	}
	var d struct {
		Repository *struct {
			Issue *struct {
				Comments struct {
					Nodes []struct {
						Author *struct {
							Login string `json:"login"`
						} `json:"author"`
						Association string    `json:"authorAssociation"`
						Body        string    `json:"body"`
						CreatedAt   time.Time `json:"createdAt"`
					} `json:"nodes"`
				} `json:"comments"`
			} `json:"issue"`
		} `json:"repository"`
	}
	vars := map[string]any{"owner": owner, "name": name, "number": number, "n": n}
	if err := c.graphql(ctx, issueCommentsQuery, vars, &d); err != nil {
		return nil, err
	}
	if d.Repository == nil || d.Repository.Issue == nil {
		return nil, ErrNotFound
	}
	var out []Comment
	for _, nd := range d.Repository.Issue.Comments.Nodes {
		cm := Comment{Association: nd.Association, Body: nd.Body, At: nd.CreatedAt}
		if nd.Author != nil {
			cm.Author = nd.Author.Login
		}
		out = append(out, cm)
	}
	return out, nil
}
