package runner

import (
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

func TestOverlappedTicketsWarnsWithoutTicketTextAndDropsEveryCopy(t *testing.T) {
	issue := func(repo string, n int, state string) github.Item {
		return github.Item{Type: "ISSUE", Repo: repo, Number: n, State: state, Title: "secret title must not leak"}
	}
	boards := []sweepBoard{
		{ref: api.BoardRef{Owner: "acme", Project: 1}, items: []github.Item{
			issue("acme/api", 4, "OPEN"),
			issue("acme/api", 5, "OPEN"),
			{Type: "DRAFT_ISSUE", Title: "draft"},
		}},
		{ref: api.BoardRef{Owner: "acme", Project: 2}, items: []github.Item{
			issue("Acme/API", 4, "CLOSED"),
			issue("acme/web", 1, "OPEN"),
		}},
	}
	drop, warnings := overlappedTickets(boards)
	if !drop["acme/api#4"] || drop["acme/api#5"] || drop["acme/web#1"] {
		t.Fatalf("drop %v", drop)
	}
	if len(warnings) != 1 || warnings[0] != "acme/api#4: on more than one Board (acme/1, acme/2)" {
		t.Fatalf("warnings %v", warnings)
	}
	if strings.Contains(warnings[0], "secret") {
		t.Fatal("the warning included Ticket text")
	}
	left := dropTickets(boards[0].items, drop)
	if len(left) != 2 || left[0].Number != 5 || left[1].Type != "DRAFT_ISSUE" {
		t.Fatalf("kept %+v", left)
	}

	closed := []sweepBoard{
		{ref: api.BoardRef{Owner: "acme", Project: 1}, items: []github.Item{issue("acme/api", 9, "CLOSED")}},
		{ref: api.BoardRef{Owner: "acme", Project: 2}, items: []github.Item{issue("acme/api", 9, "CLOSED")}},
	}
	drop, warnings = overlappedTickets(closed)
	if !drop["acme/api#9"] || len(warnings) != 0 {
		t.Fatalf("closed copies are dropped without a warning: %v %v", drop, warnings)
	}
}
