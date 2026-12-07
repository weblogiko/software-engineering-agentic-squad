package hub

import (
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

func TestARetryCapRowAgesOutWhenNothingNewHappens(t *testing.T) {
	u := newUIHarness(t)
	sw := u.sweep()
	failN(u.harness, sw, "T-1", 2) // retry limit is 2
	if body := u.page("/", u.view); !strings.Contains(body, "T-1") {
		t.Fatalf("capped ticket missing: %s", body)
	}
	// A person finished the Ticket by hand and nothing ran on it since: the row
	// does not stay for good.
	u.clk.advance(needsHumanKeep + time.Hour)
	items, err := u.s.NeedsHuman() // the sessions have expired by now; ask the store
	if err != nil || len(items) != 0 {
		t.Fatalf("a stale retry-cap row is still listed: %+v %v", items, err)
	}
}

func TestNeedsHumanEventsAreBoundedInTimeAndInTheTable(t *testing.T) {
	u := newUIHarness(t)
	add := func(ticket string) {
		t.Helper()
		if err := u.s.AddEvent("runner", api.EventRequest{Kind: "ticket.needs-human", Ticket: ticket, Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		var n int
		if err := u.s.db.QueryRow(`SELECT count(*) FROM events WHERE kind = 'ticket.needs-human'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := 0; i < 5; i++ { // five Sweeps announce the same Ticket
		add("acme/app#1")
		u.clk.advance(time.Hour)
	}
	if count() != 5 {
		t.Fatalf("%d", count())
	}
	// Long after, the next announcement prunes what is older than the page reads.
	u.clk.advance(needsHumanKeep + time.Hour)
	add("acme/app#2")
	if count() != 1 {
		t.Fatalf("the events table was not pruned: %d rows", count())
	}
	items, err := u.s.NeedsHuman()
	if err != nil || len(items) != 1 || items[0].Ticket != "acme/app#2" {
		t.Fatalf("%+v %v", items, err)
	}
}

func TestThePauseHelpSaysItStopsNewRuns(t *testing.T) {
	u := newUIHarness(t)
	if body := u.page("/status", u.op); !strings.Contains(body, "Pause stops new Sweeps and new Runs from starting") {
		t.Fatalf("%s", body)
	}
}
