package runner

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

// What the Product Owner and the Architect share: both act on a Ticket in
// Refining, read its conversation, and have the Runner write their answer
// back as a comment (ADR 0002, ADR 0004).

// Bounds on the conversation put in a prompt and on a comment the Runner writes.
const (
	maxThreadComments = 20
	maxThreadBody     = 3000
	maxListItems      = 20
	maxListItem       = 1000
	maxOneLiner       = 500
)

// ThreadComment is one comment of a Ticket's conversation as an Agent sees it.
// The Runner has already dropped comments from authors without write-level
// standing (dispatch.WaitingForReply and trustedThread). Body is untrusted.
type ThreadComment struct {
	Author string
	Squad  bool // written by the Runner for an Agent
	Body   string
}

// trustedThread keeps what may reach an Agent's prompt: comments by the Runner
// itself and by OWNER, MEMBER or COLLABORATOR humans. Comments by anyone else
// are dropped, as trustedComments does for PRs.
func trustedThread(cs []github.Comment, self string) []ThreadComment {
	var out []ThreadComment
	for _, c := range cs {
		isSelf := self != "" && strings.EqualFold(c.Author, self)
		if !isSelf && !c.Trusted() {
			continue
		}
		_, marked := dispatch.ParseMarker(c.Body)
		out = append(out, ThreadComment{Author: c.Author, Squad: isSelf && marked, Body: c.Body})
	}
	return out
}

// dispatchComments is the same conversation for dispatch's waiting check.
func dispatchComments(cs []github.Comment) []dispatch.Comment {
	out := make([]dispatch.Comment, 0, len(cs))
	for _, c := range cs {
		out = append(out, dispatch.Comment{Author: c.Author, Trusted: c.Trusted(), Body: c.Body})
	}
	return out
}

// runFence is a random per-Run name for the tags around untrusted text, so
// that text inside cannot close them.
func runFence() (string, error) {
	var n [6]byte
	if _, err := rand.Read(n[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(n[:]), nil
}

// writeTicketFence writes the Ticket and its conversation, each in a fence.
func writeTicketFence(b *strings.Builder, fence string, t Ticket, thread []ThreadComment) {
	b.WriteString("<ticket-" + fence + ">\n" + t.Key + ": " + t.Title + "\n\n" + t.Body + "\n</ticket-" + fence + ">\n\n")
	if len(thread) > maxThreadComments {
		thread = thread[len(thread)-maxThreadComments:]
	}
	b.WriteString("<comments-" + fence + ">\n")
	if len(thread) == 0 {
		b.WriteString("(no comments)\n")
	}
	for _, c := range thread {
		who := oneLineMax(c.Author, 80)
		if c.Squad {
			who += " (the squad's Runner, writing for an Agent)"
		}
		b.WriteString("--- " + who + "\n" + clipUTF8(c.Body, maxThreadBody) + "\n")
	}
	b.WriteString("</comments-" + fence + ">\n")
}

func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + " [cut]"
}

// strictDecode decodes one JSON object into v: unknown fields and trailing
// data are errors.
func strictDecode(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("no structured answer")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("the answer was not valid")
	}
	if dec.More() {
		return errors.New("the answer has trailing data")
	}
	return nil
}

// checkList checks an Agent's list of one-line items: between min and max
// items, none blank, none over maxListItem bytes.
func checkList(name string, items []string, min, max int) error {
	if len(items) < min || len(items) > max {
		return fmt.Errorf("%s needs %d to %d items", name, min, max)
	}
	for _, it := range items {
		if strings.TrimSpace(it) == "" || len(it) > maxListItem {
			return fmt.Errorf("%s has an empty or too long item", name)
		}
	}
	return nil
}

// bullets renders a list as one-line Markdown items.
func bullets(items []string) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString("- " + oneLineMax(it, maxListItem) + "\n")
	}
	return b.String()
}

// agentMarker is the first line of a comment the Runner writes for an Agent.
func agentMarker(agent, kind, runID string) string {
	return "<!-- squad:v1 agent=" + agent + " kind=" + kind + " run=" + runID + " -->\n\n"
}

// boardCard is a Ticket's card on the Board, for the writes an Agent's answer
// asks the Runner to make.
type boardCard struct {
	Board   github.Project
	Columns map[string]string
	ItemID  string
}

func (c boardCard) valid() bool { return c.ItemID != "" && c.Board.ID != "" }

func (c boardCard) move(ctx context.Context, gh *github.Client, stage string) error {
	col := c.Columns[stage]
	if col == "" {
		return fmt.Errorf("the Board has no column for %q", stage)
	}
	return gh.MoveItem(ctx, c.Board, c.ItemID, col)
}

func (c boardCard) setRole(ctx context.Context, gh *github.Client, role string) error {
	board, err := gh.EnsureRoleField(ctx, c.Board)
	if err != nil {
		return err
	}
	return gh.SetRole(ctx, board, c.ItemID, role)
}
