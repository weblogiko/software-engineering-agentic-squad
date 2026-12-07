package hub

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

func TestPauseAlsoRefusesNewRunsInASweepAlreadyUnderway(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	h.activateRepo("o/r")
	sw := h.sweep()
	if code, out := h.startRun(sw, "o/r#1"); code != 200 && code != 201 {
		t.Fatalf("before the pause: %d %v", code, out)
	}
	if err := h.s.SetPaused(true, "alice"); err != nil {
		t.Fatal(err)
	}
	code, out := h.startRun(sw, "o/r#2")
	if code != 409 || out["reason"] != api.ReasonPaused {
		t.Fatalf("paused: %d %v", code, out)
	}
	// The Run that had started is untouched.
	var running int
	_ = h.s.db.QueryRow(`SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&running)
	if running != 1 {
		t.Fatalf("running Runs: %d", running)
	}
	if err := h.s.SetPaused(false, "alice"); err != nil {
		t.Fatal(err)
	}
	if code, out := h.startRun(sw, "o/r#2"); code != 200 && code != 201 {
		t.Fatalf("after resume: %d %v", code, out)
	}
}

func TestNeedsHumanListsTicketsAgentsMovedThere(t *testing.T) {
	u := newUIHarness(t)
	_ = u.s.AddEvent("runner", api.EventRequest{Kind: "ticket.needs-human", Ticket: "acme/app#5", Message: "an Agent moved the Ticket to Needs Human"})
	_ = u.s.AddEvent("runner", api.EventRequest{Kind: "pr.needs-human", Ticket: "acme/app#6", Message: "merge conflict"})
	body := u.page("/", u.view)
	if !strings.Contains(body, "acme/app#5") || !strings.Contains(body, "Ticket in Needs Human") || !strings.Contains(body, "acme/app#6") || !strings.Contains(body, "PR flagged by the Runner") {
		t.Fatalf("%s", body)
	}
}
