package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const issueCommentsQuery = `query IssueComments($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    issue(number: $number) {
      comments(last: 100) { pageInfo { hasPreviousPage startCursor } nodes { ` + commentFields + ` } }
    }
  }
}`

const issueCommentsBeforeQuery = `query IssueCommentsBefore($owner: String!, $name: String!, $number: Int!, $before: String!) {
  repository(owner: $owner, name: $name) {
    issue(number: $number) {
      comments(last: 100, before: $before) { pageInfo { hasPreviousPage startCursor } nodes { ` + commentFields + ` } }
    }
  }
}`

// IssueComments reads the newest TrustedWindow conversation comments of an
// issue written by authorised authors (the Runner's own login self, and
// OWNER, MEMBER or COLLABORATOR), oldest first. The conversation is paged
// backwards and strangers' comments are dropped as they are read, so a flood
// of them cannot push a trusted comment out of the window. At most maxPages
// pages are read; past that the window holds what was found. The text is
// untrusted even when the author is not.
func (c *Client) IssueComments(ctx context.Context, full string, number int, self string) ([]Comment, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return nil, err
	}
	if number < 1 {
		return nil, errors.New("github: reading comments needs an issue number")
	}
	type issueConn struct {
		Repository *struct {
			Issue *struct {
				Comments gqlComments `json:"comments"`
			} `json:"issue"`
		} `json:"repository"`
	}
	read := func(query string, before string) (gqlComments, error) {
		vars := map[string]any{"owner": owner, "name": name, "number": number}
		if before != "" {
			vars["before"] = before
		}
		var d issueConn
		if err := c.graphql(ctx, query, vars, &d); err != nil {
			return gqlComments{}, err
		}
		if d.Repository == nil || d.Repository.Issue == nil {
			return gqlComments{}, ErrNotFound
		}
		return d.Repository.Issue.Comments, nil
	}
	first, err := read(issueCommentsQuery, "")
	if err != nil {
		return nil, err
	}
	got, err := walkBack(self, false, first.Nodes, first.PageInfo, func(before string) ([]gqlComment, gqlPage, error) {
		p, err := read(issueCommentsBeforeQuery, before)
		return p.Nodes, p.PageInfo, err
	})
	if err != nil {
		return nil, err
	}
	if len(got) > TrustedWindow {
		got = got[len(got)-TrustedWindow:]
	}
	return got, nil
}

// FullComment is one comment of a whole conversation, whoever wrote it, with
// the facts needed to label it.
type FullComment struct {
	Author      string
	Association string
	// Trusted is the same rule as Authorised for the Runner's own login self.
	Trusted bool
	Body    string
	At      time.Time
}

// FullThread is a conversation as it is, strangers included. It is context
// for a reader that needs to see what was said around a trusted request, never
// the input to a decision: nothing in it may be treated as a request or
// instruction unless Trusted.
type FullThread struct {
	Comments []FullComment
	// Truncated is true when the conversation was longer than the bounds, so
	// some comments are missing (the newest that fit are kept).
	Truncated bool
}

// Bounds on IssueThreadFull.
const (
	MaxFullComments    = 500
	MaxFullBytes       = 100 << 10
	maxFullCommentBody = 5000
	fullPage           = 100
)

// IssueThreadFull reads a Ticket's (or a PR's conversation's) comments in
// full, including those of authors who are not trusted, each labelled with its
// author, GitHub's association for them and whether it Trusted. Nothing reads
// this by default: every other read in this package drops strangers' comments
// (see IssueComments). It is for the one place that explicitly needs the whole
// conversation as context, and it is bounded: at most MaxFullComments comments
// are read (the oldest are kept if there are more, and Truncated is set), each
// is cut at 5000 bytes, and when the total is over MaxFullBytes the oldest
// comments are dropped first.
func (c *Client) IssueThreadFull(ctx context.Context, full string, number int, self string) (FullThread, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return FullThread{}, err
	}
	if number < 1 {
		return FullThread{}, errors.New("github: reading comments needs an issue number")
	}
	var out FullThread
	for page := 1; len(out.Comments) < MaxFullComments; page++ {
		path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=%d&page=%d", owner, name, number, fullPage, page)
		resp, raw, err := c.do(ctx, http.MethodGet, path, nil)
		if err != nil {
			return FullThread{}, err
		}
		if resp.StatusCode != http.StatusOK {
			return FullThread{}, c.apiError(resp, raw)
		}
		var in []struct {
			User *struct {
				Login string `json:"login"`
			} `json:"user"`
			Association string    `json:"author_association"`
			Body        string    `json:"body"`
			CreatedAt   time.Time `json:"created_at"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return FullThread{}, errors.New("github: unexpected response reading comments")
		}
		for _, n := range in {
			cm := FullComment{Association: n.Association, Body: clipBody(n.Body, maxFullCommentBody), At: n.CreatedAt}
			if n.User != nil {
				cm.Author = n.User.Login
			}
			cm.Trusted = authorised(self, cm.Author, cm.Association)
			if len(out.Comments) >= MaxFullComments {
				out.Truncated = true
				break
			}
			out.Comments = append(out.Comments, cm)
		}
		if len(in) < fullPage {
			break
		}
		if len(out.Comments) >= MaxFullComments {
			out.Truncated = true // a full page at the cap: there may be more
			break
		}
	}
	// The byte bound drops the oldest first.
	size := 0
	keep := len(out.Comments)
	for i := len(out.Comments) - 1; i >= 0; i-- {
		size += len(out.Comments[i].Body) + len(out.Comments[i].Author) + 64
		if size > MaxFullBytes {
			keep = len(out.Comments) - 1 - i
			out.Truncated = true
			break
		}
	}
	out.Comments = out.Comments[len(out.Comments)-keep:]
	return out, nil
}

func clipBody(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return strings.TrimRight(s[:cut], "\n") + " [cut]"
}
