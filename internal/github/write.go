package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// MaxCommentLen is below GitHub's own limit (65536), so a comment is never
// rejected for size.
const MaxCommentLen = 60000

func splitRepo(full string) (string, string, error) {
	owner, name, ok := strings.Cut(full, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("github: %q is not owner/name", full)
	}
	return owner, name, nil
}

// NewPR is a pull request to open.
type NewPR struct {
	Title string
	Body  string
	Head  string // branch with the changes
	Base  string // branch to merge into
	Draft bool
}

// OpenedPR is a pull request just opened.
type OpenedPR struct {
	Number int
	URL    string
}

// CreatePR opens a pull request. The Runner does this, never an Agent
// (decision 39).
func (c *Client) CreatePR(ctx context.Context, full string, pr NewPR) (OpenedPR, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return OpenedPR{}, err
	}
	if pr.Title == "" || pr.Head == "" || pr.Base == "" {
		return OpenedPR{}, fmt.Errorf("github: a pull request needs a title, head and base")
	}
	body := map[string]any{"title": pr.Title, "body": clip(Neutralise(pr.Body)), "head": pr.Head, "base": pr.Base, "draft": pr.Draft}
	resp, raw, err := c.do(ctx, http.MethodPost, "/repos/"+owner+"/"+name+"/pulls", body)
	if err != nil {
		return OpenedPR{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		return OpenedPR{}, c.apiError(resp, raw)
	}
	var out struct {
		Number int    `json:"number"`
		URL    string `json:"html_url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Number == 0 {
		return OpenedPR{}, fmt.Errorf("github: unexpected response opening a pull request")
	}
	return OpenedPR{Number: out.Number, URL: out.URL}, nil
}

// Comment posts a conversation comment on a pull request.
func (c *Client) Comment(ctx context.Context, full string, number int, body string) error {
	owner, name, err := splitRepo(full)
	if err != nil {
		return err
	}
	if number < 1 || strings.TrimSpace(body) == "" {
		return fmt.Errorf("github: a comment needs a PR number and text")
	}
	resp, raw, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, name, number), map[string]any{"body": clip(Neutralise(body))})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return c.apiError(resp, raw)
	}
	return nil
}

// Neutralise defuses text an Agent wrote before the Runner posts it under its
// own account: an @mention would notify a stranger as the Runner, and a
// Markdown image would make GitHub fetch a URL of the Agent's choosing when a
// human views the page. A zero-width space after "@" stops the mention and one
// inside "![" stops the image; links are left alone. Every comment, issue and
// PR body the Runner writes passes through here.
func Neutralise(s string) string {
	const zwsp = "\u200b"
	s = strings.ReplaceAll(s, "@", "@"+zwsp)
	return strings.ReplaceAll(s, "![", "!"+zwsp+"[")
}

func clip(s string) string {
	if len(s) <= MaxCommentLen {
		return s
	}
	cut := MaxCommentLen
	for cut > 0 && s[cut]&0xC0 == 0x80 { // do not split a UTF-8 character
		cut--
	}
	return s[:cut] + "\n\n[truncated]"
}

// Issue is a Ticket's issue. Title and Body are untrusted.
type Issue struct {
	// NodeID is GraphQL's id for the issue, needed to put it on a Project or
	// link it to another issue.
	NodeID string
	Number int
	Title  string
	Body   string
	Open   bool
	// Author is the login of whoever opened the issue and Association is
	// GitHub's author_association for them (OWNER, MEMBER, NONE...).
	Author      string
	Association string
}

// AuthorTrusted is Comment.Trusted for the issue's author.
func (i Issue) AuthorTrusted() bool { return TrustedAssociation(i.Association) }

// maxIssueBody bounds what is read, so a huge issue cannot flood a prompt.
const maxIssueBody = 20000

// Issue reads one issue.
func (c *Client) Issue(ctx context.Context, full string, number int) (Issue, error) {
	owner, name, err := splitRepo(full)
	if err != nil {
		return Issue{}, err
	}
	resp, raw, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/issues/%d", owner, name, number), nil)
	if err != nil {
		return Issue{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Issue{}, c.apiError(resp, raw)
	}
	var in struct {
		NodeID string `json:"node_id"`
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
		User   *struct {
			Login string `json:"login"`
		} `json:"user"`
		Association string `json:"author_association"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Number != number {
		return Issue{}, fmt.Errorf("github: unexpected response reading an issue")
	}
	body := in.Body
	if len(body) > maxIssueBody {
		cut := maxIssueBody
		for cut > 0 && body[cut]&0xC0 == 0x80 {
			cut--
		}
		body = body[:cut] + "\n[truncated]"
	}
	is := Issue{NodeID: in.NodeID, Number: in.Number, Title: in.Title, Body: body, Open: in.State == "open", Association: in.Association}
	if in.User != nil {
		is.Author = in.User.Login
	}
	return is, nil
}
