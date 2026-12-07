package runner

import (
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

// The Architect's gate entry has a fixed shape the Runner writes (gateBody)
// and reads back here. What the Implementation Agent is told to do comes from
// this parse of an entry the Runner's own login wrote, never from a label in
// the text the Agent reads: a human comment that imitates a gate entry is
// just a human comment (it has no header the Runner believes, and the text of
// a comment is never promoted to a section of the prompt).
const (
	gateAcceptedHeading = "Accepted changes:"
	gateDeclinedHeading = "Declined, do not make these:"
	gateReasonsHeading  = "Reasons:"
)

// gateSections reads the bullet lists under the headings of a gate entry's
// body. The summary is quoted ("> ") by gateBody, so no line of it can equal a
// heading, and every item is one line.
func gateSections(body string) (accepted, declined, reasons []string) {
	var into *[]string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, " \t\r")
		switch line {
		case gateAcceptedHeading:
			into = &accepted
			continue
		case gateDeclinedHeading:
			into = &declined
			continue
		case gateReasonsHeading:
			into = &reasons
			continue
		}
		if item, ok := strings.CutPrefix(line, "- "); ok && into != nil {
			*into = append(*into, item)
		} else if line != "" {
			into = nil
		}
	}
	return accepted, declined, reasons
}

// lastPushIndex is where the work since the Runner's last Implementation push
// starts in a PR's comments.
func lastPushIndex(d github.PRDetail, self string) int {
	start := 0
	for i, c := range d.Comments {
		if h, ok := trail.Parse(c.Body); ok && strings.EqualFold(c.Author, self) && h.Agent == trail.Implementation && h.Kind == trail.KindPush {
			start = i + 1
		}
	}
	return start
}

// acceptedByGate is the Architect's accepted list when the newest entry the
// Runner wrote since the last push is a "go" gate. Older gates are superseded
// and a "no go" accepts nothing.
func acceptedByGate(d github.PRDetail, self string) ([]string, bool) {
	var newest *trail.Header
	var body string
	for _, c := range d.Comments[lastPushIndex(d, self):] {
		if h, ok := trail.Parse(c.Body); ok && strings.EqualFold(c.Author, self) {
			hh := h
			newest, body = &hh, c.Body
		}
	}
	if newest == nil || newest.Kind != trail.KindGate || newest.Verdict != trail.Go {
		return nil, false
	}
	accepted, _, _ := gateSections(body)
	return accepted, len(accepted) > 0
}

// declinedSince lists what the Architect turned down since the Reviewer's last
// verdict: the declined items of a "go" gate and the reasons of a "no go". The
// Reviewer is shown it so that it does not ask for the same thing again.
func declinedSince(d github.PRDetail, self string) []string {
	var out []string
	for _, c := range d.Comments {
		h, ok := trail.Parse(c.Body)
		if !ok || !strings.EqualFold(c.Author, self) {
			continue
		}
		switch {
		case h.Kind == trail.KindVerdict:
			out = nil // asked afresh; earlier rulings were answered by this review
		case h.Kind == trail.KindGate:
			_, declined, reasons := gateSections(c.Body)
			out = append(out, declined...)
			for _, r := range reasons {
				out = append(out, "(the whole request was declined) "+r)
			}
		}
	}
	return out
}
