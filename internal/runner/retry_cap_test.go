package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func TestRetryCapMovesTheCardAndComments(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := r.pm.GH.MoveItem(context.Background(), r.proj, r.job.ItemID, "Ready"); err != nil {
		t.Fatal(err)
	}
	s, events := retryCapSweep(t, r)
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "product-owner", "3 failed attempts in a row; a human must look at this Ticket")
	if r.status(1) != "Needs Human" {
		t.Fatalf("status %q", r.status(1))
	}
	if len(r.repo.Issues[0].Comments) != 1 {
		t.Fatalf("comments %+v", r.repo.Issues[0].Comments)
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "<!-- squad:v1 agent=product-owner kind=retry-cap -->") ||
		!strings.Contains(body, "**Product Owner:**") ||
		!strings.Contains(body, "was in Ready and is now in Needs Human") ||
		!strings.Contains(body, "3 failed attempts in a row") {
		t.Fatalf("%s", body)
	}
	if dispatch.WaitingForReply([]dispatch.Comment{{Author: "bot", Body: body}}, "bot") {
		t.Fatal("retry-cap waits for a reply")
	}
	if !s.handed["acme/api#1"] {
		t.Fatal("the Ticket was not marked handed")
	}
	if len(*events) != 1 || (*events)[0].Kind != EventTicketNeedsHuman || (*events)[0].Ticket != "acme/api#1" || (*events)[0].SweepID != "sw" ||
		!strings.Contains((*events)[0].Message, "3 failed attempts in a row") {
		t.Fatalf("events %+v", *events)
	}
}

func TestRetryCapCommentFailurePutsTheCardBack(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	r.fake.AddCard(r.fake.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 99, Title: "ghost", State: "OPEN"}, "Ready")
	s, events := retryCapSweep(t, r)
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#99", "reviewer", "3 failed attempts in a row; a human must look at this Ticket")
	if r.status(99) != "Ready" {
		t.Fatalf("status %q, want the card back in Ready", r.status(99))
	}
	if !strings.Contains(out.String(), "could not comment") {
		t.Fatalf("the move was never followed by a comment attempt:\n%s", out.String())
	}
	if len(r.repo.Issues[0].Comments) != 0 {
		t.Fatalf("commented on the wrong issue: %+v", r.repo.Issues[0].Comments)
	}
	if s.handed["acme/api#99"] || len(*events) != 0 {
		t.Fatalf("handed %v events %+v", s.handed["acme/api#99"], *events)
	}
}

func TestRetryCapLeavesACardWhenTheColumnIsMissing(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, _ := retryCapSweep(t, r)
	s.workCfg.Board.Columns = map[string]string{"To Do": "Todo"}
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) != "Todo" {
		t.Fatalf("status %q", r.status(1))
	}
	if len(r.repo.Issues[0].Comments) != 0 || !strings.Contains(out.String(), "no such column") {
		t.Fatalf("comments %d\n%s", len(r.repo.Issues[0].Comments), out.String())
	}
}

func TestRetryCapDoesNotClaimAHandoffTheHubRejected(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := r.pm.GH.MoveItem(context.Background(), r.proj, r.job.ItemID, "Ready"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: api.ErrBadRequest})
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := &Sweep{
		Hub: hub, Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		workGH: r.pm.GH, workBoard: &r.proj,
		workCfg: api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}},
	}
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) != "Needs Human" || len(r.repo.Issues[0].Comments) != 1 {
		t.Fatalf("status %q comments %d", r.status(1), len(r.repo.Issues[0].Comments))
	}
	if s.handed["acme/api#1"] || strings.Contains(out.String(), "[needs-human]") || !strings.Contains(out.String(), "failure streak stays open") {
		t.Fatalf("handed %v\n%s", s.handed["acme/api#1"], out.String())
	}
}

func TestRetryCapLeavesACardAPersonMovedDuringTheComment(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := r.pm.GH.MoveItem(context.Background(), r.proj, r.job.ItemID, "Ready"); err != nil {
		t.Fatal(err)
	}
	r.fake.IssueCommentStatus = func(number int) int {
		p := r.fake.Projects[0]
		var ready string
		for _, o := range p.Options {
			if o.Name == "In Progress" {
				ready = o.ID
			}
		}
		for i := range p.Cards {
			if p.Cards[i].Number == number {
				p.Cards[i].StatusID = ready
			}
		}
		return http.StatusInternalServerError
	}
	s, events := retryCapSweep(t, r)
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) != "In Progress" {
		t.Fatalf("status %q, the person's column must stand", r.status(1))
	}
	if len(r.repo.Issues[0].Comments) != 0 || s.handed["acme/api#1"] || len(*events) != 0 || !strings.Contains(out.String(), "a person moved it") {
		t.Fatalf("comments %d handed %v events %d\n%s", len(r.repo.Issues[0].Comments), s.handed["acme/api#1"], len(*events), out.String())
	}
}

func TestRetryCapWhenTheCardIsNotOnTheBoard(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, events := retryCapSweep(t, r)
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#2", "implementation-go", "3 failed attempts in a row")
	if r.status(1) != "Todo" || len(*events) != 0 || !strings.Contains(out.String(), "not on the Board") {
		t.Fatalf("status %q events %d\n%s", r.status(1), len(*events), out.String())
	}
}

func TestWithRunRetryCapHandsTheTicketOverAndDoesNotStartTheAgent(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := r.pm.GH.MoveItem(context.Background(), r.proj, r.job.ItemID, "In Progress"); err != nil {
		t.Fatal(err)
	}
	var runs int
	var events []api.EventRequest
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/runs":
			mu.Lock()
			runs++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(api.ErrorBody{
				Error: api.ErrRefused, Reason: api.ReasonRetryCap,
				Detail: "3 failed attempts in a row; a human must look at this Ticket",
			})
		case req.URL.Path == "/events":
			var e api.EventRequest
			if err := json.NewDecoder(req.Body).Decode(&e); err != nil {
				t.Error(err)
			}
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := &Sweep{Hub: hub, Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.workGH, s.workBoard = r.pm.GH, &r.proj
	s.workCfg = api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}}
	ran := false
	status, stop := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "implementation-go", "m", func(context.Context, string) (api.RunFinishRequest, string, error) {
		ran = true
		return api.RunFinishRequest{}, "", nil
	})
	if ran || status != "" || stop {
		t.Fatalf("ran %v status %q stop %v", ran, status, stop)
	}
	if r.status(1) != "Needs Human" {
		t.Fatalf("status %q\n%s", r.status(1), out.String())
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "kind=retry-cap") || !strings.Contains(body, "**Implementation:**") ||
		!strings.Contains(body, "was in In Progress") || !strings.Contains(body, "3 failed attempts in a row") {
		t.Fatalf("%s", body)
	}
	if len(events) != 1 || events[0].Kind != EventTicketNeedsHuman {
		t.Fatalf("events %+v", events)
	}
	if !strings.Contains(out.String(), "[refused]") || !strings.Contains(out.String(), "[needs-human]") {
		t.Fatalf("%s", out.String())
	}
	// A later ask in the same Sweep must not start a Run: the hand-off closed the streak.
	// A different spelling of the repo is still that Ticket.
	status, stop = s.withRun(context.Background(), "sw", "Acme/API#1", "Acme/API", "reviewer", "m", func(context.Context, string) (api.RunFinishRequest, string, error) {
		t.Fatal("the Agent ran after the hand-off")
		return api.RunFinishRequest{}, "", nil
	})
	if status != "" || stop || runs != 1 || len(r.repo.Issues[0].Comments) != 1 {
		t.Fatalf("status %q stop %v runs %d comments %d\n%s", status, stop, runs, len(r.repo.Issues[0].Comments), out.String())
	}
}

func TestWithRunBusyDoesNotMoveTheCard(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, _ := fakeHub(t, refusal(api.ReasonTicketBusy), 200)
	s.workGH, s.workBoard = r.pm.GH, &r.proj
	s.workCfg = api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}}
	status, stop := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "reviewer", "m", func(context.Context, string) (api.RunFinishRequest, string, error) {
		t.Fatal("do ran")
		return api.RunFinishRequest{}, "", nil
	})
	if status != "" || stop || r.status(1) != "Todo" || len(r.repo.Issues[0].Comments) != 0 {
		t.Fatalf("status %q stop %v column %q comments %d", status, stop, r.status(1), len(r.repo.Issues[0].Comments))
	}
}

func TestRetryCapOnShape2MovesTheOneBoardThatHoldsTheTicket(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, events := retryCapSweep(t, r)
	s.workBoard = nil
	s.workCfg = api.ConfigBody{}
	s.workBoards = []sweepBoard{{
		ref:   api.BoardRef{Owner: "acme", Project: 1, Columns: r.job.Columns},
		repos: []string{"acme/api"}, explicit: true, project: r.proj,
		items: []github.Item{{Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN"}},
	}}
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) != "Needs Human" || len(r.repo.Issues[0].Comments) != 1 {
		t.Fatalf("status %q comments %d", r.status(1), len(r.repo.Issues[0].Comments))
	}
	if len(*events) != 1 || (*events)[0].Kind != EventTicketNeedsHuman {
		t.Fatalf("events %+v", *events)
	}
}

func TestRetryCapOnShape2LeavesATicketOnTwoBoards(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, events := retryCapSweep(t, r)
	s.workBoard = nil
	s.workCfg = api.ConfigBody{}
	card := []github.Item{{Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN"}}
	one := sweepBoard{
		ref:   api.BoardRef{Owner: "acme", Project: 1, Columns: r.job.Columns},
		repos: []string{"acme/api"}, explicit: true, project: r.proj, items: card,
	}
	other := one
	other.ref.Project = 2
	s.workBoards = []sweepBoard{one, other}
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) == "Needs Human" || len(*events) != 0 || !strings.Contains(out.String(), "cannot move the card") {
		t.Fatalf("status %q events %d\n%s", r.status(1), len(*events), out.String())
	}
}

func TestRetryCapOnShape2LeavesABoardThatDoesNotAttachTheRepo(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	s, events := retryCapSweep(t, r)
	s.workBoard = nil
	s.workCfg = api.ConfigBody{}
	s.workBoards = []sweepBoard{{
		ref:   api.BoardRef{Owner: "acme", Project: 1, Columns: r.job.Columns},
		repos: []string{"acme/web"}, explicit: true, project: r.proj,
		items: []github.Item{{Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN"}},
	}}
	var out bytes.Buffer
	s.Out = &out
	s.handoffRetryCap(context.Background(), "sw", "acme/api#1", "reviewer", "3 failed attempts in a row")
	if r.status(1) == "Needs Human" || len(*events) != 0 || !strings.Contains(out.String(), "cannot move the card") {
		t.Fatalf("status %q events %d\n%s", r.status(1), len(*events), out.String())
	}
}

func retryCapSweep(t *testing.T, r *pmRig) (*Sweep, *[]api.EventRequest) {
	t.Helper()
	events := &[]api.EventRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/events" {
			http.NotFound(w, req)
			return
		}
		var e api.EventRequest
		if err := json.NewDecoder(req.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		*events = append(*events, e)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := &Sweep{
		Hub: hub, Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		workGH: r.pm.GH, workBoard: &r.proj,
		workCfg: api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}},
	}
	return s, events
}
