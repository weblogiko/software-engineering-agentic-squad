// Package trail is the PR Trail: the machine-readable header every Agent
// comment starts with, and the deterministic routing that decides from a pull
// request's state and its trail who acts next (decision 29). It has no I/O.
//
// Ticket, PR and comment text is untrusted (prompt injection). A header is
// therefore believed only on a comment written by the Runner's own GitHub
// login; anyone else's comment is just a human comment, whatever it contains.
package trail

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Agent roles that write to a PR Trail.
const (
	Implementation = "implementation"
	Reviewer       = "reviewer"
	Architect      = "architect"
)

// Kinds of trail entry.
const (
	KindPush     = "push"     // Implementation pushed changes and asks for review
	KindVerdict  = "verdict"  // Reviewer decided
	KindQuestion = "question" // an Agent asks a human; waiting-for-reply
	KindGate     = "gate"     // the Architect's go/no-go on a change request (decision 30)
)

// Verdicts of the Architect's gate.
const (
	Go   = "go"
	NoGo = "no_go"
)

// Verdicts of a Reviewer.
const (
	Approved         = "approved"
	ChangesRequested = "changes_requested"
)

const (
	prefix = "<!-- squad:v1 "
	suffix = " -->"
)

// Header is the first line of every Agent comment.
type Header struct {
	Agent   string // implementation, reviewer or architect
	Kind    string // push, verdict, question or gate
	Verdict string // for Kind verdict (approved, changes_requested) and gate (go, no_go)
	Round   int    // review round this entry belongs to, from 1
	SHA     string // the PR head the entry is about
	Run     string // Run Ledger id
	// Covers is the time of the newest comment the Agent had in front of it
	// when its Run was routed (verdict and gate entries). A Run takes minutes,
	// and a human comment posted meanwhile lands before the entry in the trail
	// without having been read; Route compares it with Covers and does not
	// treat that comment as judged. Zero means the entry does not say.
	Covers time.Time
}

// Validate reports whether the header can be written.
func (h Header) Validate() error {
	switch h.Agent {
	case Implementation, Reviewer, Architect:
	default:
		return fmt.Errorf("trail: unknown agent %q", h.Agent)
	}
	switch h.Kind {
	case KindPush, KindQuestion:
		if h.Agent == Architect {
			return fmt.Errorf("trail: the architect only writes gate entries")
		}
		if h.Verdict != "" {
			return fmt.Errorf("trail: a %s entry has no verdict", h.Kind)
		}
	case KindVerdict:
		if h.Agent != Reviewer {
			return fmt.Errorf("trail: only the reviewer gives a verdict")
		}
		if h.Verdict != Approved && h.Verdict != ChangesRequested {
			return fmt.Errorf("trail: unknown verdict %q", h.Verdict)
		}
	case KindGate:
		if h.Agent != Architect {
			return fmt.Errorf("trail: only the architect writes a gate")
		}
		if h.Verdict != Go && h.Verdict != NoGo {
			return fmt.Errorf("trail: unknown gate verdict %q", h.Verdict)
		}
	default:
		return fmt.Errorf("trail: unknown kind %q", h.Kind)
	}
	if h.Round < 1 {
		return fmt.Errorf("trail: round must be at least 1")
	}
	for _, v := range []string{h.SHA, h.Run} {
		if strings.ContainsAny(v, " \t\r\n=<>\x00") {
			return fmt.Errorf("trail: bad value %q", v)
		}
	}
	return nil
}

// Format renders the header line.
func (h Header) Format() (string, error) {
	if err := h.Validate(); err != nil {
		return "", err
	}
	parts := []string{"agent=" + h.Agent, "kind=" + h.Kind}
	if h.Verdict != "" {
		parts = append(parts, "verdict="+h.Verdict)
	}
	parts = append(parts, "round="+strconv.Itoa(h.Round))
	if h.SHA != "" {
		parts = append(parts, "sha="+h.SHA)
	}
	if !h.Covers.IsZero() {
		parts = append(parts, "covers="+h.Covers.UTC().Format(time.RFC3339))
	}
	if h.Run != "" {
		parts = append(parts, "run="+h.Run)
	}
	return prefix + strings.Join(parts, " ") + suffix, nil
}

// Parse reads the header from the first line of a comment body. It reports
// false if the body does not start with a valid header.
func Parse(body string) (Header, bool) {
	line, _, _ := strings.Cut(strings.TrimLeft(body, " \t\r\n"), "\n")
	line = strings.TrimRight(line, " \t\r")
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) {
		return Header{}, false
	}
	var h Header
	for _, kv := range strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, prefix), suffix)) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return Header{}, false
		}
		switch k {
		case "agent":
			h.Agent = v
		case "kind":
			h.Kind = v
		case "verdict":
			h.Verdict = v
		case "round":
			n, err := strconv.Atoi(v)
			if err != nil {
				return Header{}, false
			}
			h.Round = n
		case "sha":
			h.SHA = v
		case "covers":
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return Header{}, false
			}
			h.Covers = t
		case "run":
			h.Run = v
		default:
			return Header{}, false
		}
	}
	if h.Validate() != nil {
		return Header{}, false
	}
	return h, true
}

// Comment is one PR comment, oldest first in a Trail. Review summaries and
// inline review comments are part of it, merged by time.
type Comment struct {
	Author string
	Body   string
	At     time.Time
}

// CI is the state of the PR's checks on its current head.
type CI string

const (
	CIGreen   CI = "green"
	CIFailed  CI = "failed"
	CIPending CI = "pending"
	CINone    CI = "none" // the repo reports no checks
)

// MaxRounds is how many times a Reviewer may request changes before a human
// must step in (decision 29).
const MaxRounds = 3

// PR is what routing needs to know about a pull request.
type PR struct {
	Draft      bool
	HeadSHA    string
	CI         CI
	NeedsHuman bool // the Ticket carries needs-human
	Comments   []Comment
}

// Actions the router can choose.
const (
	ActNone           = "none"           // not a squad PR, or nothing to do
	ActReviewer       = "reviewer"       // launch the Reviewer
	ActImplementation = "implementation" // launch the Implementation Agent
	ActArchitect      = "architect"      // launch the Architect to gate a change request
	ActWait           = "wait"           // wait for a human or for CI
	ActNeedsHuman     = "needs-human"    // stop and ask a human
)

// Decision is the routing result.
type Decision struct {
	Action string
	Reason string
	Round  int // the review round the next Run belongs to
}

// Option changes how Route decides.
type Option func(*routeOpts)

type routeOpts struct{ gate bool }

// WithArchitectGate makes a Reviewer change request, or a human comment, go to
// the Architect for a go/no-go before the Implementation Agent acts (decision
// 30). Without it Route sends them straight to Implementation, which is what
// the Runner wants when the Architect is not enabled. Gate entries already in
// the trail are honoured either way. CI failures are never gated: CI is
// objective. A human's reply to an Agent's question is an answer, not a
// request, and is not gated either.
func WithArchitectGate() Option { return func(o *routeOpts) { o.gate = true } }

// Route decides who acts next on a PR. self is the Runner's own GitHub login:
// only its comments are trusted to carry a header. Route is deterministic and
// never reads comment text beyond the header.
func Route(pr PR, self string, opts ...Option) Decision {
	var o routeOpts
	for _, f := range opts {
		f(&o)
	}
	if self == "" {
		return Decision{Action: ActNone, Reason: "the Runner's login is unknown"}
	}
	if pr.NeedsHuman {
		return Decision{Action: ActNone, Reason: "the Ticket is marked needs-human"}
	}
	if pr.Draft {
		return Decision{Action: ActNone, Reason: "the PR is a draft"}
	}

	var last *Header // newest trusted entry
	lastIdx := -1
	changes := 0
	for i, c := range pr.Comments {
		if !strings.EqualFold(c.Author, self) {
			continue
		}
		h, ok := Parse(c.Body)
		if !ok {
			continue
		}
		hh := h
		last, lastIdx = &hh, i
		if h.Kind == KindVerdict && h.Verdict == ChangesRequested {
			changes++
		}
	}
	if last == nil {
		return Decision{Action: ActNone, Reason: "no squad entry in the trail; not a squad PR"}
	}
	round := changes + 1

	// Any comment after the newest entry that is not itself a trusted header is
	// a human's. That includes a comment from the Runner's own account without
	// a header: the Runner's token is often the user's own login, and the user
	// must still be heard.
	//
	// A verdict or a gate entry also says how far its Agent had read (Covers).
	// A human comment that landed before the entry but after that time was
	// posted while the Agent worked and has not been judged: it counts as a
	// new comment.
	isHeader := func(c Comment) bool {
		_, ok := Parse(c.Body)
		return ok && strings.EqualFold(c.Author, self)
	}
	pending := false
	for _, c := range pr.Comments[lastIdx+1:] {
		if !isHeader(c) {
			pending = true
		}
	}
	if !pending && !last.Covers.IsZero() && (last.Kind == KindGate || last.Kind == KindVerdict) {
		for _, c := range pr.Comments[:lastIdx] {
			if !isHeader(c) && c.At.After(last.Covers) {
				pending = true
			}
		}
	}
	if pending {
		if o.gate && last.Kind != KindQuestion {
			return Decision{Action: ActArchitect, Round: round, Reason: "a human commented after the last squad entry; the Architect decides whether to act"}
		}
		return Decision{Action: ActImplementation, Round: round, Reason: "a human commented after the last squad entry"}
	}

	switch {
	case last.Kind == KindGate:
		// The gate is newer than the request it answers; a request that came
		// after it was handled above (a human comment) or is the newest entry
		// itself (a verdict), so a gate here covers everything before it, down
		// to the time it says it had read up to.
		if last.Verdict == NoGo {
			// Unlike "waiting for CI", this wait ends only when a person acts,
			// so it is a needs-human, which the Hub lists.
			return Decision{Action: ActNeedsHuman, Round: round, Reason: "the Architect declined the request; a human must decide"}
		}
		return Decision{Action: ActImplementation, Round: round, Reason: "the Architect approved the request"}

	case last.Kind == KindQuestion:
		return Decision{Action: ActWait, Round: round, Reason: "waiting for a human to answer the question"}

	case last.Agent == Implementation: // a push asking for review
		switch pr.CI {
		case CIPending:
			return Decision{Action: ActWait, Round: round, Reason: "waiting for CI to finish"}
		case CIFailed:
			return Decision{Action: ActImplementation, Round: round, Reason: "CI is failing on the pushed changes"}
		}
		return Decision{Action: ActReviewer, Round: round, Reason: "changes pushed; ready for review"}

	case last.Verdict == ChangesRequested:
		if changes >= MaxRounds {
			return Decision{Action: ActNeedsHuman, Round: round,
				Reason: fmt.Sprintf("the Reviewer requested changes %d times; a human must decide", changes)}
		}
		if o.gate {
			return Decision{Action: ActArchitect, Round: round, Reason: "the Reviewer requested changes; the Architect decides whether to act"}
		}
		return Decision{Action: ActImplementation, Round: round, Reason: "the Reviewer requested changes"}

	default: // approved
		if last.SHA != pr.HeadSHA {
			return Decision{Action: ActReviewer, Round: round, Reason: "commits were pushed after the approval; it no longer applies"}
		}
		switch pr.CI {
		case CIGreen:
			return Decision{Action: ActWait, Round: round, Reason: "approved with green CI; waiting for a human to merge"}
		case CIPending:
			return Decision{Action: ActWait, Round: round, Reason: "approved; waiting for CI to finish"}
		case CIFailed:
			return Decision{Action: ActImplementation, Round: round, Reason: "approved, but CI is failing"}
		default:
			return Decision{Action: ActNeedsHuman, Round: round, Reason: "approved, but the repo reports no CI checks, so the approval cannot count; a human must confirm"}
		}
	}
}
