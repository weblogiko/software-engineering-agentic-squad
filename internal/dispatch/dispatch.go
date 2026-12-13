// Package dispatch holds the Dispatch Plan: what the PM's Triage Run may ask
// for and the deterministic checks the Runner applies before launching
// anything (ADR 0004). The PM only proposes; nothing here trusts it.
package dispatch

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Agent names as the Hub's enabled_agents list and the Run Ledger know them.
const (
	AgentPM        = "pm"
	AgentPO        = "product-owner" // the name `squad init` enables
	AgentArchitect = "architect"
	// Implementation Agents are per Stack: "implementation-" + the Stack.
	ImplementationPrefix = "implementation-"
)

// Stages as CONTEXT.md names them.
const (
	StageToDo       = "To Do"
	StageRefining   = "Refining"
	StagePlanned    = "Planned"
	StageReady      = "Ready"
	StageInProgress = "In Progress"
)

// Roles a card may carry (the Project's Role field).
const (
	RolePO             = "PO"
	RoleArchitect      = "Architect"
	RoleImplementation = "Implementation"
)

// Limits on a plan, so a runaway PM cannot flood the Runner.
const (
	MaxEntries = 50
	MaxReason  = 500
)

// Candidate is a Ticket as the Board shows it, reduced to what dispatch
// decisions need. Titles and bodies are deliberately absent: they are untrusted
// text and the validator has no use for them.
type Candidate struct {
	Ref   string // "owner/name#number"
	Stage string // a Stage name, "" if the card is in a column the squad ignores
	Role  string // "", PO, Architect or Implementation
	Stack string // the repo's Stack
	// NeedsHuman is true when the Ticket is in Needs Human: Agents ignore it
	// until a human acts (CONTEXT.md).
	NeedsHuman bool
	// Busy is true when a Run is already in progress on the Ticket (Run Ledger).
	Busy bool
	// ResumePM is true when this In Progress or Planned card is a parent whose
	// children are all in Done, so the PM reads it again.
	ResumePM bool
	// WaitingForReply is true when an Agent asked a question (or handed the
	// Ticket to a human) and no human has commented since: see
	// WaitingForReply in thread.go. No Agent acts until that changes.
	WaitingForReply bool
	// Blockers are the open Tickets this one waits for.
	Blockers []string
}

// Allowed returns the Agents that may act on the Ticket given where it is:
// the deterministic part of routing. Empty means nobody should (a column the
// squad ignores, Needs Human, an In Progress card whose children are not done,
// or a Role/Stage mismatch).
func (c Candidate) Allowed() []string {
	if c.NeedsHuman || c.WaitingForReply {
		return nil
	}
	switch c.Stage {
	case StageToDo:
		return []string{AgentPM}
	case StageRefining:
		switch c.Role {
		case RoleArchitect:
			return []string{AgentArchitect}
		case "", RolePO:
			return []string{AgentPO}
		}
		// A Refining card whose Role is Implementation waits for a human to
		// move it to Ready.
	case StageInProgress, StagePlanned:
		// A parent parked here goes back to the PM once every child is in Done.
		// Until then the column is ignored, so no Agent touches the parent
		// while its children are still being worked.
		if c.ResumePM {
			return []string{AgentPM}
		}
	case StageReady:
		// Implementation starts only from a card a human moved to Ready.
		if c.Stack != "" && (c.Role == "" || c.Role == RoleImplementation) {
			return []string{ImplementationPrefix + c.Stack}
		}
	}
	return nil
}

// Entry is one Run the PM asks for.
type Entry struct {
	Agent  string   `json:"agent"`
	Ticket string   `json:"ticket"`
	Reason string   `json:"reason"`
	After  []string `json:"after,omitempty"` // Tickets whose Runs must finish first
}

// Plan is the Triage Run's structured output.
type Plan struct {
	Entries []Entry `json:"entries"`
}

// Schema is the JSON schema given to the Triage Run's CLI.
const Schema = `{"type":"object","additionalProperties":false,"required":["entries"],"properties":{"entries":{"type":"array","maxItems":50,"items":{"type":"object","additionalProperties":false,"required":["agent","ticket","reason"],"properties":{"agent":{"type":"string","maxLength":64},"ticket":{"type":"string","maxLength":200},"reason":{"type":"string","maxLength":500},"after":{"type":"array","maxItems":10,"items":{"type":"string","maxLength":200}}}}}}}`

// Parse reads a plan strictly: unknown fields, trailing data and oversized
// plans are errors.
func Parse(raw json.RawMessage) (Plan, error) {
	var p Plan
	if len(bytes.TrimSpace(raw)) == 0 {
		return p, errors.New("the Triage Run gave no structured plan")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Plan{}, fmt.Errorf("the plan is not valid: %w", err)
	}
	if dec.More() {
		return Plan{}, errors.New("the plan has trailing data")
	}
	if len(p.Entries) > MaxEntries {
		return Plan{}, fmt.Errorf("the plan has %d entries; the limit is %d", len(p.Entries), MaxEntries)
	}
	return p, nil
}

// World is what a plan is checked against.
type World struct {
	Candidates []Candidate
	// Enabled is the Hub's enabled_agents list.
	Enabled []string
	// ActiveRepos are the repos the Runner may act on.
	ActiveRepos []string
}

// Rejection is a plan entry that was not accepted, with the reason. Reasons
// are fixed strings built from checked values only, so they are safe to log.
type Rejection struct {
	Entry  Entry
	Reason string
}

var refRE = regexp.MustCompile(`^([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)#([0-9]{1,9})$`)

// RepoOf returns the repo part of a Ticket ref, or "" if it is malformed.
func RepoOf(ref string) string {
	m := refRE.FindStringSubmatch(ref)
	if m == nil {
		return ""
	}
	return m[1]
}

// Validate checks every entry independently of what the PM said about it and
// returns the accepted entries in an order that respects "after" (a Ticket is
// listed after the Tickets it waits for), plus the rejections.
//
// An entry is accepted only if: the Ticket is on the Board and its repo is
// active; the Agent is enabled; the Agent is one the Ticket's Stage and Role
// allow; the Ticket is not Needs Human, not busy, and has no open blocker
// outside the plan; it appears once; and its "after" Tickets are in the plan
// without forming a cycle.
func Validate(p Plan, w World) (accepted []Entry, rejected []Rejection) {
	byRef := map[string]Candidate{}
	for _, c := range w.Candidates {
		byRef[c.Ref] = c
	}
	enabled := set(w.Enabled)
	active := set(w.ActiveRepos)

	seen := map[string]bool{}
	var ok []Entry
	reject := func(e Entry, why string) { rejected = append(rejected, Rejection{Entry: e, Reason: why}) }
	for _, e := range p.Entries {
		c, known := byRef[e.Ticket]
		switch {
		case !refRE.MatchString(e.Ticket) || !known:
			reject(e, "the Ticket is not on the Board")
		case !active[RepoOf(e.Ticket)]:
			reject(e, "the Ticket's repo is not active")
		case seen[e.Ticket]:
			reject(e, "the Ticket appears more than once in the plan")
		case c.NeedsHuman:
			reject(e, "the Ticket needs a human")
		case c.Busy:
			reject(e, "a Run is already in progress on the Ticket")
		case !enabled[e.Agent]:
			reject(e, "the Agent is not enabled")
		case !contains(c.Allowed(), e.Agent):
			reject(e, "the Agent may not act on a Ticket in this Stage and Role")
		case len(e.Reason) == 0 || len(e.Reason) > MaxReason:
			reject(e, "the reason is missing or too long")
		default:
			seen[e.Ticket] = true
			ok = append(ok, e)
		}
	}

	// A Ticket with an open blocker may run only if its blocker is also in the
	// plan and listed in "after"; otherwise the Run would start on work that
	// cannot succeed yet.
	inPlan := map[string]bool{}
	for _, e := range ok {
		inPlan[e.Ticket] = true
	}
	var ready []Entry
	for _, e := range ok {
		c := byRef[e.Ticket]
		after := set(e.After)
		why := ""
		for _, b := range c.Blockers {
			if !inPlan[b] || !after[b] {
				why = "the Ticket is blocked by an open Ticket that is not planned before it"
			}
		}
		for _, a := range e.After {
			if !inPlan[a] || a == e.Ticket {
				why = "an \"after\" Ticket is not in the plan"
			}
		}
		if why != "" {
			reject(e, why)
			continue
		}
		ready = append(ready, e)
	}
	// Rejecting an entry can orphan another that waited for it: repeat until
	// stable, then order.
	for {
		inPlan = map[string]bool{}
		for _, e := range ready {
			inPlan[e.Ticket] = true
		}
		var next []Entry
		for _, e := range ready {
			orphan := false
			for _, a := range e.After {
				if !inPlan[a] {
					orphan = true
				}
			}
			if orphan {
				reject(e, "an \"after\" Ticket was rejected")
				continue
			}
			next = append(next, e)
		}
		if len(next) == len(ready) {
			break
		}
		ready = next
	}
	ordered, cyclic := order(ready)
	for _, e := range cyclic {
		reject(e, "the plan's \"after\" links form a cycle")
	}
	return ordered, rejected
}

// order lists entries so each comes after those it waits for (Kahn's
// algorithm, keeping the PM's order among independent entries). Entries left
// over are on a cycle.
func order(es []Entry) (ordered, cyclic []Entry) {
	done := map[string]bool{}
	left := append([]Entry(nil), es...)
	for len(left) > 0 {
		var rest []Entry
		progress := false
		for _, e := range left {
			ready := true
			for _, a := range e.After {
				if !done[a] {
					ready = false
				}
			}
			if ready {
				ordered = append(ordered, e)
				done[e.Ticket] = true
				progress = true
			} else {
				rest = append(rest, e)
			}
		}
		if !progress {
			return ordered, rest
		}
		left = rest
	}
	return ordered, nil
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Summary is a count-only line for logs: plan text is untrusted.
func Summary(accepted []Entry, rejected []Rejection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d accepted, %d rejected", len(accepted), len(rejected))
	return b.String()
}
