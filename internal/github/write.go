package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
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
// own account: an @mention would notify a stranger as the Runner, and an image
// (Markdown, or an HTML tag that loads something) would make GitHub fetch a
// URL of the Agent's choosing when a human views the page. A zero-width space
// after "@" stops the mention, one inside "![" stops a Markdown image, and the
// "<" of an HTML tag that loads a resource is written as &lt;. Links are left
// alone. Every comment, issue and PR body the Runner writes passes through
// here, and only when posting: what is read back is raw.
//
// Code is left exactly as it is. A mention or an image inside a code span or
// a closed fenced block is inert on GitHub, and the next Agent reads these
// comments back (accepted lists, findings), so an "@Override" or a
// "git@github.com:" inside backticks must not gain an invisible character
// that an Agent would then copy into a file. The code recognised is
// deliberately narrow, and over-neutralising is always the safe error: a
// closed ``` or ~~~ fence (up to three spaces of indent) and a backtick span
// closed by a run of the same length within its paragraph. If the text outside
// code contains any raw HTML tag, GitHub may treat what follows as an HTML
// block, where backticks mean nothing, so then nothing is exempt.
func Neutralise(s string) string {
	segs := splitCode(s)
	rawHTML := false
	for _, sg := range segs {
		if !sg.code && htmlTagRe.MatchString(sg.text) {
			rawHTML = true
		}
	}
	var b strings.Builder
	for _, sg := range segs {
		if sg.code && !rawHTML {
			b.WriteString(sg.text)
			continue
		}
		b.WriteString(neutraliseText(sg.text))
	}
	return b.String()
}

// htmlTagRe matches the start of a raw HTML tag (not "<!--", which the squad's
// own marker line uses and which GitHub hides).
var htmlTagRe = regexp.MustCompile(`<[A-Za-z/]`)

// loadingTagRe matches the start of an HTML tag that makes the page load a
// resource.
var loadingTagRe = regexp.MustCompile(`(?i)<(img|picture|source|video|audio|iframe|embed|object|svg|link|input)\b`)

func neutraliseText(s string) string {
	const zwsp = "\u200b"
	s = strings.ReplaceAll(s, "@", "@"+zwsp)
	s = strings.ReplaceAll(s, "![", "!"+zwsp+"[")
	return loadingTagRe.ReplaceAllStringFunc(s, func(m string) string { return "&lt;" + m[1:] })
}

type segment struct {
	text string
	code bool
}

// splitCode cuts s into code and non-code segments as described on Neutralise.
func splitCode(s string) []segment {
	var out []segment
	lines := strings.SplitAfter(s, "\n")
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			out = append(out, splitSpans(text.String())...)
			text.Reset()
		}
	}
	for i := 0; i < len(lines); i++ {
		ch, n, ok := fenceOpen(lines[i])
		if ok {
			end := -1
			for j := i + 1; j < len(lines); j++ {
				if fenceClose(lines[j], ch, n) {
					end = j
					break
				}
			}
			if end >= 0 {
				flush()
				out = append(out, segment{text: strings.Join(lines[i:end+1], ""), code: true})
				i = end
				continue
			}
		}
		text.WriteString(lines[i])
	}
	flush()
	return out
}

// fenceOpen reports whether a line opens a fenced block: up to three spaces,
// then three or more backticks (with none in the info string) or tildes.
func fenceOpen(line string) (ch byte, n int, ok bool) {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 || len(t) < 3 || (t[0] != '`' && t[0] != '~') {
		return 0, 0, false
	}
	ch = t[0]
	for n < len(t) && t[n] == ch {
		n++
	}
	if n < 3 || (ch == '`' && strings.Contains(t[n:], "`")) {
		return 0, 0, false
	}
	return ch, n, true
}

// fenceClose reports whether a line closes a fence opened with n of ch.
func fenceClose(line string, ch byte, n int) bool {
	t := strings.TrimLeft(line, " ")
	if len(line)-len(t) > 3 {
		return false
	}
	t = strings.TrimRight(t, " \t\r\n")
	if len(t) < n {
		return false
	}
	return strings.Trim(t, string(ch)) == ""
}

// splitSpans cuts a stretch of text into inline code spans and the rest. A
// span is a run of backticks closed by a run of the same length in the same
// paragraph (no blank line between).
func splitSpans(s string) []segment {
	var out []segment
	start, i := 0, 0
	for i < len(s) {
		if s[i] != '`' {
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '`' {
			j++
		}
		run := s[i:j]
		close := -1
		for k := j; k < len(s); {
			if strings.HasPrefix(s[k:], "\n\n") {
				break // the paragraph ends
			}
			if s[k] != '`' {
				k++
				continue
			}
			m := k
			for m < len(s) && s[m] == '`' {
				m++
			}
			if m-k == len(run) {
				close = m
				break
			}
			k = m
		}
		if close < 0 {
			i = j // an unmatched run is literal text
			continue
		}
		if i > start {
			out = append(out, segment{text: s[start:i]})
		}
		out = append(out, segment{text: s[i:close], code: true})
		start, i = close, close
	}
	if start < len(s) {
		out = append(out, segment{text: s[start:]})
	}
	return out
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

// AuthorTrusted reports whether the issue's author is authorised: the Runner's
// own login (self), or Trusted by the same rule as Comment.Trusted (OWNER,
// MEMBER or COLLABORATOR; MEMBER is any member of the repo's organisation).
// A Ticket whose author is not gets no Agent Run, ever.
func (i Issue) AuthorTrusted(self string) bool { return authorised(self, i.Author, i.Association) }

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
