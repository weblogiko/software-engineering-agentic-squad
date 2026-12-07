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
	body := map[string]any{"title": pr.Title, "body": clip(pr.Body), "head": pr.Head, "base": pr.Base, "draft": pr.Draft}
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
	resp, raw, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, name, number), map[string]any{"body": clip(body)})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return c.apiError(resp, raw)
	}
	return nil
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
