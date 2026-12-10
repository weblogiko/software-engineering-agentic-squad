package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

func TestTicketOfTrustsOnlyTheRunnersOwnPRsOnTheirOwnBranch(t *testing.T) {
	good := github.PR{Author: "Squad-Bot", HeadRef: "squad/acme-api-12"}
	d := github.PRDetail{Body: "Implements acme/api#12.\n\nmore"}
	if tk, n, ok := ticketOf(good, d, "squad-bot", "acme/api"); !ok || n != 12 || tk.Key != "acme/api#12" {
		t.Fatalf("%+v %d %v", tk, n, ok)
	}
	for name, c := range map[string]struct {
		pr   github.PR
		body string
		repo string
	}{
		"someone else's PR":  {github.PR{Author: "mallory", HeadRef: "squad/acme-api-12"}, "Implements acme/api#12.", "acme/api"},
		"not a squad branch": {github.PR{Author: "squad-bot", HeadRef: "feat/x"}, "Implements acme/api#12.", "acme/api"},
		"branch/ticket skew": {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-99"}, "Implements acme/api#12.", "acme/api"},
		"other repo ticket":  {github.PR{Author: "squad-bot", HeadRef: "squad/evil-repo-1"}, "Implements evil/repo#1.", "acme/api"},
		"no claim":           {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-12"}, "just a PR", "acme/api"},
		"claim not at start": {github.PR{Author: "squad-bot", HeadRef: "squad/acme-api-12"}, "see Implements acme/api#12.", "acme/api"},
	} {
		if _, _, ok := ticketOf(c.pr, github.PRDetail{Body: c.body}, "squad-bot", c.repo); ok {
			t.Errorf("%s: trusted", name)
		}
	}
}

func TestFeedbackIsEverythingAfterTheLastPush(t *testing.T) {
	c := func(a, b string) github.Comment { return github.Comment{Author: a, Body: b} }
	d := github.PRDetail{Comments: []github.Comment{
		c("squad-bot", "<!-- squad:v1 agent=implementation kind=push round=1 -->\nold"),
		c("bob", "stale remark"),
		c("squad-bot", "<!-- squad:v1 agent=implementation kind=push round=2 -->\nnewer push"),
		c("squad-bot", "<!-- squad:v1 agent=reviewer kind=verdict verdict=changes_requested round=2 -->\n- add a test"),
		c("alice", "also rename it"),
	}}
	got := feedbackFor(d, "squad-bot", trail.CIGreen)
	if strings.Contains(got, "stale remark") || !strings.Contains(got, "From the reviewer (round 2)") || !strings.Contains(got, "add a test") || !strings.Contains(got, "From alice:") {
		t.Fatal(got)
	}
	if got := feedbackFor(github.PRDetail{Comments: d.Comments[:1]}, "squad-bot", trail.CIFailed); !strings.HasPrefix(got, "CI is failing") {
		t.Fatalf("CI failure not reported: %q", got)
	}
	long := github.PRDetail{Comments: []github.Comment{c("bob", strings.Repeat("x", 50000))}}
	if got := feedbackFor(long, "squad-bot", trail.CIGreen); len(got) > maxFeedback+20 {
		t.Fatalf("feedback not bounded: %d", len(got))
	}
}

func TestFeedbackKeepsTheNewestCommentsAndValidUTF8(t *testing.T) {
	c := func(a, b string) github.Comment { return github.Comment{Author: a, Body: b} }
	var cs []github.Comment
	for i := 0; i < 10; i++ {
		cs = append(cs, c("bob", strings.Repeat("é", 4000)))
	}
	cs = append(cs, c("alice", "the latest word"))
	got := feedbackFor(github.PRDetail{Comments: cs}, "squad-bot", trail.CIGreen)
	if !utf8.ValidString(got) || !strings.Contains(got, "the latest word") || !strings.Contains(got, "earlier comments were left out") || len(got) > maxFeedback+100 {
		t.Fatalf("valid=%v len=%d", utf8.ValidString(got), len(got))
	}
	// One comment alone over the budget is cut on a character boundary.
	one := feedbackFor(github.PRDetail{Comments: []github.Comment{c("bob", strings.Repeat("é", 30000))}}, "squad-bot", trail.CIGreen)
	if !utf8.ValidString(one) || len(one) > maxFeedback+20 {
		t.Fatalf("valid=%v len=%d", utf8.ValidString(one), len(one))
	}
}

func TestOnlyTheGoStackHasAnImplementationAgent(t *testing.T) {
	if implementationAgent("go") != "implementation-go" || implementationAgent("python") != "" || implementationAgent("") != "" {
		t.Fatal("stack to agent mapping")
	}
}

// fakeHub answers the Run endpoints. start decides how /runs answers; beat
// how a heartbeat does.
func fakeHub(t *testing.T, start func() (int, api.ErrorBody), beat int) (*Sweep, *[]api.RunFinishRequest) {
	t.Helper()
	var mu sync.Mutex
	var finished []api.RunFinishRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/runs":
			if code, eb := start(); code != 200 {
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(eb)
				return
			}
			_ = json.NewEncoder(w).Encode(api.RunStartResponse{ID: "run_x", HeartbeatIntervalSeconds: 1})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			if beat != 200 {
				w.WriteHeader(beat)
				_ = json.NewEncoder(w).Encode(api.ErrorBody{Error: api.ErrConflict})
				return
			}
			_, _ = w.Write([]byte("{}"))
		case strings.HasSuffix(r.URL.Path, "/finish"):
			var f api.RunFinishRequest
			_ = json.NewDecoder(r.Body).Decode(&f)
			mu.Lock()
			finished = append(finished, f)
			mu.Unlock()
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(srv.Close)
	hc, err := NewHubClient(strings.TrimPrefix(srv.URL, "http://"), secrets.New("s"), nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Sweep{Hub: hc, Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, &finished
}

func refusal(reason string) func() (int, api.ErrorBody) {
	return func() (int, api.ErrorBody) {
		return 409, api.ErrorBody{Error: api.ErrRefused, Reason: reason}
	}
}

func TestWithRunRefusalReasonsDecideWhetherToKeepGoing(t *testing.T) {
	never := func(context.Context, string) (api.RunFinishRequest, string, error) {
		t.Fatal("do ran without a lease")
		return api.RunFinishRequest{}, "", nil
	}
	for reason, wantStop := range map[string]bool{
		api.ReasonBudgetExhausted: true, api.ReasonConcurrency: true, api.ReasonSweepNotActive: true, api.ReasonAgentDisabled: true, api.ReasonPaused: true,
		api.ReasonTicketBusy: false, api.ReasonRetryCap: false,
	} {
		s, fin := fakeHub(t, refusal(reason), 200)
		status, stop := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "reviewer", "m", never)
		if status != "" || stop != wantStop || len(*fin) != 0 {
			t.Errorf("%s: status %q stop %v", reason, status, stop)
		}
	}
	// A Hub that cannot be asked stops the Sweep's work instead of failing once per PR.
	s, _ := fakeHub(t, func() (int, api.ErrorBody) { return 500, api.ErrorBody{Error: "internal"} }, 200)
	if status, stop := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "reviewer", "m", never); status != "" || !stop {
		t.Fatalf("status %q stop %v", status, stop)
	}
}

func TestWithRunRecordsTheOutcome(t *testing.T) {
	ok := func(context.Context, string) (api.RunFinishRequest, string, error) {
		return api.RunFinishRequest{Status: api.RunSucceeded}, "note", nil
	}
	start := func() (int, api.ErrorBody) { return 200, api.ErrorBody{} }
	s, fin := fakeHub(t, start, 200)
	if status, stop := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "reviewer", "m", ok); status != api.RunSucceeded || stop || len(*fin) != 1 {
		t.Fatalf("status %q stop %v %v", status, stop, *fin)
	}

	// An interrupted Sweep records cancelled, but never rewrites a Run that had already succeeded.
	ctx, cancel := context.WithCancel(context.Background())
	interrupted := func(context.Context, string) (api.RunFinishRequest, string, error) {
		cancel()
		return api.RunFinishRequest{Status: api.RunFailed}, "", errors.New("killed")
	}
	s, _ = fakeHub(t, start, 200)
	if status, _ := s.withRun(ctx, "sw", "acme/api#1", "acme/api", "reviewer", "m", interrupted); status != api.RunCancelled {
		t.Fatalf("interrupted Sweep recorded %q", status)
	}
	ctx, cancel = context.WithCancel(context.Background())
	pushedThenInterrupted := func(context.Context, string) (api.RunFinishRequest, string, error) {
		cancel()
		return api.RunFinishRequest{Status: api.RunSucceeded}, "", nil
	}
	s, _ = fakeHub(t, start, 200)
	if status, _ := s.withRun(ctx, "sw", "acme/api#1", "acme/api", "reviewer", "m", pushedThenInterrupted); status != api.RunSucceeded {
		t.Fatalf("a succeeded Run was recorded %q", status)
	}
}

func TestWithRunStopsTheAgentWhenTheLeaseIsLost(t *testing.T) {
	s, _ := fakeHub(t, func() (int, api.ErrorBody) { return 200, api.ErrorBody{} }, 409)
	waits := func(rctx context.Context, _ string) (api.RunFinishRequest, string, error) {
		select {
		case <-rctx.Done():
			return api.RunFinishRequest{Status: api.RunFailed, Error: "the Run was cancelled"}, "", rctx.Err()
		case <-time.After(10 * time.Second):
			return api.RunFinishRequest{Status: api.RunSucceeded}, "", nil
		}
	}
	if status, _ := s.withRun(context.Background(), "sw", "acme/api#1", "acme/api", "reviewer", "m", waits); status != api.RunFailed {
		t.Fatalf("a Run that lost its lease was recorded %q", status)
	}
}

func TestNoteNeedsHumanAnnouncesWhenNoAgentRuns(t *testing.T) {
	var bodies []api.EventRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events" {
			http.NotFound(w, r)
			return
		}
		var e api.EventRequest
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, e)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := &Sweep{Hub: hub, Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{
		Board: &api.BoardRef{Columns: map[string]string{"Needs Human": "Needs Human", "To Do": "To Do"}},
		Repos: []api.RepoRef{{FullName: "acme/api"}},
	}
	items := []github.Item{
		{Type: "ISSUE", State: "OPEN", Repo: "acme/api", Number: 1, Status: "Needs Human"},
		{Type: "ISSUE", State: "OPEN", Repo: "acme/api", Number: 2, Status: "To Do"},
	}
	got := s.noteNeedsHuman(context.Background(), "sw", cfg, items, []string{"acme/api"})
	if !got["acme/api#1"] || got["acme/api#2"] {
		t.Fatalf("map: %v", got)
	}
	if len(bodies) != 1 || bodies[0].Kind != EventTicketNeedsHuman || bodies[0].Ticket != "acme/api#1" || bodies[0].SweepID != "sw" {
		t.Fatalf("events: %+v", bodies)
	}
}

func TestNoteNeedsHumanClosesACardTheSummaryCounts(t *testing.T) {
	var tickets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EventRequest
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		tickets = append(tickets, e.Ticket)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := &Sweep{Hub: hub, Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: map[string]string{"Needs Human": "Needs Human"}}}
	items := []github.Item{
		{Type: "ISSUE", State: "CLOSED", Repo: "acme/api", Number: 1, Status: "Needs Human"},
		{Type: "issue", State: "OPEN", Repo: "other/repo", Number: 2, Status: "Needs Human"},
		{Type: "PULL_REQUEST", State: "OPEN", Repo: "acme/api", Number: 3, Status: "Needs Human"},
		{Type: "ISSUE", State: "OPEN", Repo: "acme/api", Number: 4, Status: "To Do"},
	}
	got := s.noteNeedsHuman(context.Background(), "sw", cfg, items, nil)
	if got["acme/api#1"] || !got["other/repo#2"] || got["acme/api#3"] || got["acme/api#4"] {
		t.Fatalf("map: %v", got)
	}
	if strings.Join(tickets, ",") != "acme/api#1,other/repo#2" {
		t.Fatalf("events: %v", tickets)
	}
}

func TestNoteNeedsHumanReportsAColumnSharedWithAnotherStage(t *testing.T) {
	var tickets []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e api.EventRequest
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		tickets = append(tickets, e.Ticket)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	hub, err := NewHubClient(srv.Listener.Addr().String(), secrets.New("s"), srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	s := &Sweep{Hub: hub, Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: map[string]string{"Done": "Blocked", "Needs Human": "Blocked"}}}
	items := []github.Item{{Type: "ISSUE", State: "OPEN", Repo: "acme/api", Number: 1, Status: "Blocked"}}
	if got := s.noteNeedsHuman(context.Background(), "sw", cfg, items, nil); !got["acme/api#1"] || len(tickets) != 1 {
		t.Fatalf("map %v events %v", got, tickets)
	}
}

func TestNoteNeedsHumanWarnsWhenTheHubRejectsTheReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	s := &Sweep{Hub: hub, Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{
		Board: &api.BoardRef{Columns: map[string]string{"Needs Human": "Needs Human"}},
		Repos: []api.RepoRef{{FullName: "acme/api"}},
	}
	items := []github.Item{{Type: "ISSUE", State: "OPEN", Repo: "acme/api", Number: 1, Status: "Needs Human"}}
	got := s.noteNeedsHuman(context.Background(), "sw", cfg, items, []string{"acme/api"})
	if !got["acme/api#1"] || !strings.Contains(out.String(), "failure streak stays open") {
		t.Fatalf("map %v\n%s", got, out.String())
	}
}
