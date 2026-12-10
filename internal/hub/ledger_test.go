package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

const runnerSecret = "runner-secret-for-tests"

// harness drives the Runner API through its real handler, with a fake clock.
type harness struct {
	t   *testing.T
	s   *Store
	h   http.Handler
	clk *fakeClock
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s := newStore(t)
	clk := newClock()
	s.SetClock(clk.now)
	srv := NewServer(s, quietLog(), secrets.New(runnerSecret))
	return &harness{t: t, s: s, h: srv.RunnerHandler(), clk: clk}
}

func (h *harness) call(method, path string, body any) (int, map[string]any) {
	h.t.Helper()
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Authorization", "Bearer "+runnerSecret)
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// configure replaces the active config.
func (h *harness) configure(mod func(*api.ConfigBody)) {
	h.t.Helper()
	c := api.DefaultConfig()
	c.EnabledAgents = []string{"implementation-go", "reviewer-go"}
	c.Concurrency = 4
	mod(&c)
	if _, err := h.s.AddConfigVersion(c, "test", ""); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) sweep() string {
	h.t.Helper()
	code, out := h.call("POST", "/sweeps", nil)
	if code != 201 {
		h.t.Fatalf("start sweep: %d %v", code, out)
	}
	return out["id"].(string)
}

func (h *harness) activateRepo(name string) {
	h.t.Helper()
	sw := h.sweep()
	code, out := h.call("POST", "/sweeps/"+sw+"/preflight", api.PreflightRequest{Checks: []api.Check{{Name: "repo access", Status: api.CheckOK, Repo: name}}})
	if code != 200 {
		h.t.Fatalf("preflight: %d %v", code, out)
	}
	if code, out := h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"}); code != 200 {
		h.t.Fatalf("finish: %d %v", code, out)
	}
}

func runReq(sweep, ticket string) api.RunStartRequest {
	return api.RunStartRequest{SweepID: sweep, Ticket: ticket, Agent: "implementation-go", Platform: "claude", Model: "sonnet"}
}

func (h *harness) startRun(sweep, ticket string) (int, map[string]any) {
	return h.call("POST", "/runs", runReq(sweep, ticket))
}

func TestConfigIsSeededVersionedAndAppendOnly(t *testing.T) {
	h := newHarness(t)
	code, out := h.call("GET", "/config", nil)
	if code != 200 || out["version"] != float64(1) || out["author"] != "host" {
		t.Fatalf("first GET: %d %v", code, out)
	}
	body := out["body"].(map[string]any)
	if len(body["enabled_agents"].([]any)) != 0 {
		t.Fatal("seeded config must enable nothing")
	}
	h.configure(func(c *api.ConfigBody) { c.Concurrency = 2 })
	_, out = h.call("GET", "/config", nil)
	if out["version"] != float64(2) || out["author"] != "test" {
		t.Fatalf("after edit: %v", out)
	}
	var n, active int
	_ = h.s.db.QueryRow(`SELECT count(*), sum(active) FROM config_versions`).Scan(&n, &active)
	if n != 2 || active != 1 {
		t.Fatalf("history rows %d, active %d: history must be kept and exactly one active", n, active)
	}
	if _, err := h.s.AddConfigVersion(api.ConfigBody{}, "x", ""); err == nil {
		t.Fatal("an invalid config must not be stored")
	}
}

func TestSweepLeaseLifecycle(t *testing.T) {
	h := newHarness(t)
	sw := h.sweep()

	code, out := h.call("POST", "/sweeps", nil)
	if code != 409 || out["error"] != api.ErrSweepActive {
		t.Fatalf("second sweep: %d %v", code, out)
	}
	h.clk.advance(100 * time.Second)
	code, out = h.call("POST", "/sweeps/"+sw+"/heartbeat", nil)
	if code != 200 || int64(out["lease_expires_at"].(float64)) != h.clk.now().Unix()+int64(api.SweepLease/time.Second) {
		t.Fatalf("heartbeat: %d %v", code, out)
	}
	// Still held past the original expiry because of the heartbeat.
	h.clk.advance(250 * time.Second)
	if code, _ := h.call("POST", "/sweeps", nil); code != 409 {
		t.Fatal("heartbeat must keep the lease")
	}
	if code, _ := h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished", Summary: map[string]any{"new": 0}}); code != 200 {
		t.Fatal("finish")
	}
	if code, _ := h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"}); code != 200 {
		t.Fatal("finish must be idempotent")
	}
	if code, _ := h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "failed"}); code != 409 {
		t.Fatal("changing a finished sweep's status must conflict")
	}
	if code, _ := h.call("POST", "/sweeps/"+sw+"/heartbeat", nil); code != 409 {
		t.Fatal("a finished sweep cannot heartbeat")
	}
	if code, _ := h.call("POST", "/sweeps", nil); code != 201 {
		t.Fatal("a new Sweep may start once the last one finished")
	}
	if code, _ := h.call("POST", "/sweeps/nope/heartbeat", nil); code != 404 {
		t.Fatal("unknown sweep")
	}
	if code, _ := h.call("POST", "/sweeps/x/finish", api.SweepFinishRequest{Status: "weird"}); code != 400 && code != 404 {
		t.Fatalf("bad status: %d", code)
	}
}

func TestExpiredSweepLeaseIsTakenOver(t *testing.T) {
	h := newHarness(t)
	old := h.sweep()
	h.clk.advance(api.SweepLease + time.Second)
	if code, out := h.call("POST", "/sweeps", nil); code != 201 {
		t.Fatalf("a crashed Runner's lease must lapse: %d %v", code, out)
	}
	var status string
	_ = h.s.db.QueryRow(`SELECT status FROM sweeps WHERE id = ?`, old).Scan(&status)
	if status != "abandoned" {
		t.Fatalf("old sweep status %q, want abandoned", status)
	}
}

func TestPauseRefusesNewSweepsOnly(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	h.activateRepo("o/r")
	if err := h.s.SetPaused(true, "alice"); err != nil {
		t.Fatal(err)
	}
	if code, out := h.call("POST", "/sweeps", nil); code != 409 || out["error"] != api.ErrPaused {
		t.Fatalf("paused: %d %v", code, out)
	}
	if err := h.s.SetPaused(false, "alice"); err != nil {
		t.Fatal(err)
	}
	if code, _ := h.call("POST", "/sweeps", nil); code != 201 && code != 409 {
		t.Fatalf("unpaused: %d", code)
	}
	var n int
	_ = h.s.db.QueryRow(`SELECT count(*) FROM events WHERE kind = 'pause.changed'`).Scan(&n)
	if n != 2 {
		t.Fatalf("pause changes must be audit-logged, got %d events", n)
	}
}

func TestPauseDoesNotStopRunsInFlight(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	h.activateRepo("o/r")
	sw := h.sweep()
	_, run := h.startRun(sw, "o/r#1")
	_ = h.s.SetPaused(true, "alice")
	if code, _ := h.call("POST", "/runs/"+run["id"].(string)+"/heartbeat", nil); code != 200 {
		t.Fatal("a Run in flight must keep its lease while paused")
	}
	if code, _ := h.call("POST", "/runs/"+run["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunSucceeded}); code != 200 {
		t.Fatal("a Run in flight must be able to finish while paused")
	}
}

func TestPreflightRecordsChecksAndUpdatesRepoStatus(t *testing.T) {
	h := newHarness(t)
	sw := h.sweep()
	code, out := h.call("POST", "/sweeps/"+sw+"/preflight", api.PreflightRequest{Checks: []api.Check{
		{Name: "github token scopes", Status: api.CheckOK, Detail: "project scope present"},
		{Name: "claude login", Status: api.CheckOK},
		{Name: "branch protection", Status: api.CheckFail, Detail: "cannot verify", Repo: "Acme/Api"},
		{Name: "repo access", Status: api.CheckOK, Repo: "acme/web"},
	}})
	if code != 200 || out["recorded"] != float64(4) {
		t.Fatalf("%d %v", code, out)
	}
	got := map[string]string{}
	rows, _ := h.s.db.Query(`SELECT full_name, status FROM repos`)
	for rows.Next() {
		var n, s string
		_ = rows.Scan(&n, &s)
		got[n] = s
	}
	rows.Close()
	if got["acme/api"] != "blocked" || got["acme/web"] != "active" {
		t.Fatalf("repos: %v", got)
	}
	var n int
	_ = h.s.db.QueryRow(`SELECT count(*) FROM events WHERE kind = 'preflight' AND sweep_id = ?`, sw).Scan(&n)
	if n != 4 {
		t.Fatalf("preflight events: %d", n)
	}
	// A finished Sweep takes no more checks.
	h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"})
	if code, _ := h.call("POST", "/sweeps/"+sw+"/preflight", api.PreflightRequest{Checks: []api.Check{{Name: "x", Status: api.CheckOK}}}); code != 409 {
		t.Fatalf("late preflight: %d", code)
	}
}

func TestStartRunDecisions(t *testing.T) {
	type tc struct {
		name   string
		setup  func(h *harness, sw string)
		cfg    func(*api.ConfigBody)
		req    func(*api.RunStartRequest)
		reason string // "" means granted
	}
	cases := []tc{
		{name: "granted"},
		{name: "agent not enabled", req: func(r *api.RunStartRequest) { r.Agent = "architect" }, reason: api.ReasonAgentDisabled},
		{name: "nothing enabled by default", cfg: func(c *api.ConfigBody) { c.EnabledAgents = nil }, reason: api.ReasonAgentDisabled},
		{name: "repo unknown", req: func(r *api.RunStartRequest) { r.Repo = "o/unknown" }, reason: api.ReasonRepoNotActive},
		{name: "repo active", req: func(r *api.RunStartRequest) { r.Repo = "o/r" }},
		{name: "ticket busy", setup: func(h *harness, sw string) { h.startRun(sw, "o/r#1") }, reason: api.ReasonTicketBusy},
		{name: "concurrency limit", cfg: func(c *api.ConfigBody) { c.Concurrency = 1 },
			setup: func(h *harness, sw string) { h.startRun(sw, "o/r#9") }, reason: api.ReasonConcurrency},
		{name: "retry cap after 3 failures", setup: func(h *harness, sw string) { failN(h, sw, "o/r#1", 3) }, reason: api.ReasonRetryCap},
		{name: "under the retry cap", setup: func(h *harness, sw string) { failN(h, sw, "o/r#1", 2) }},
		{name: "budget exhausted", cfg: func(c *api.ConfigBody) { c.BudgetDailyUSD = 5 },
			setup: func(h *harness, sw string) { spend(h, sw, "o/r#7", 5.0) }, reason: api.ReasonBudgetExhausted},
		{name: "budget left", cfg: func(c *api.ConfigBody) { c.BudgetDailyUSD = 5 },
			setup: func(h *harness, sw string) { spend(h, sw, "o/r#7", 4.99) }},
		{name: "budget blocked by unpriced usage", cfg: func(c *api.ConfigBody) { c.BudgetDailyUSD = 5 },
			setup: func(h *harness, sw string) { unpriced(h, sw, "o/r#8") }, reason: api.ReasonBudgetExhausted},
		{name: "unpriced usage does not block when there is no budget",
			setup: func(h *harness, sw string) { unpriced(h, sw, "o/r#8") }},
		{name: "no budget limit when zero", setup: func(h *harness, sw string) { spend(h, sw, "o/r#7", 1000) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.configure(func(cfg *api.ConfigBody) {
				if c.cfg != nil {
					c.cfg(cfg)
				}
			})
			h.activateRepo("o/r")
			sw := h.sweep()
			if c.setup != nil {
				c.setup(h, sw)
			}
			req := runReq(sw, "o/r#1")
			if c.req != nil {
				c.req(&req)
			}
			code, out := h.call("POST", "/runs", req)
			if c.reason == "" {
				if code != 201 {
					t.Fatalf("want granted, got %d %v", code, out)
				}
				return
			}
			if code != 409 || out["error"] != api.ErrRefused || out["reason"] != c.reason {
				t.Fatalf("want refusal %q, got %d %v", c.reason, code, out)
			}
		})
	}
}

// failN makes n failed Runs on a ticket.
func failN(h *harness, sw, ticket string, n int) {
	h.t.Helper()
	for i := 0; i < n; i++ {
		code, out := h.startRun(sw, ticket)
		if code != 201 {
			h.t.Fatalf("setup run %d: %d %v", i, code, out)
		}
		if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
			h.t.Fatalf("setup finish: %d %v", c, o)
		}
	}
}

func spend(h *harness, sw, ticket string, usd float64) {
	h.t.Helper()
	_, out := h.startRun(sw, ticket)
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunSucceeded, USDEstimated: usd, Measured: true}); c != 200 {
		h.t.Fatalf("spend: %d %v", c, o)
	}
}

func unpriced(h *harness, sw, ticket string) {
	h.t.Helper()
	_, out := h.startRun(sw, ticket)
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunSucceeded, TokensIn: 10, TokensOut: 4, Measured: false}); c != 200 {
		h.t.Fatalf("unpriced: %d %v", c, o)
	}
}

func TestRetryCapAttemptsAndReset(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	_, r1 := h.startRun(sw, "o/r#1")
	if r1["attempt"] != float64(1) {
		t.Fatalf("attempt %v", r1["attempt"])
	}
	h.call("POST", "/runs/"+r1["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed})
	_, r2 := h.startRun(sw, "o/r#1")
	if r2["attempt"] != float64(2) {
		t.Fatalf("attempt %v", r2["attempt"])
	}
	h.call("POST", "/runs/"+r2["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed})
	if code, out := h.startRun(sw, "o/r#1"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("third attempt: %d %v", code, out)
	}
	// Another Ticket is unaffected.
	if code, _ := h.startRun(sw, "o/r#2"); code != 201 {
		t.Fatal("other Ticket must be unaffected")
	}
	// Raising retry_limit is one way past the cap. A Sweep that saw the card in
	// Needs Human is the other (TestNeedsHumanRestartsTheRetryCount).
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 3 })
	code, out := h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(3) {
		t.Fatalf("after raising the cap: %d %v", code, out)
	}
	h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunSucceeded})
	// A success resets the count.
	_, r := h.startRun(sw, "o/r#1")
	if r["attempt"] != float64(1) {
		t.Fatalf("after a success the attempt count must restart: %v", r["attempt"])
	}
}

func TestNeedsHumanRestartsTheRetryCount(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "o/r#1", 2)
	failN(h, sw, "o/r#2", 2)
	if code, out := h.startRun(sw, "o/r#1"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("before the column: %d %v", code, out)
	}
	// The Sweep the operator ran while the card sat in Needs Human.
	h.clk.advance(time.Second)
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind:    "ticket.needs-human",
		SweepID: sw,
		Ticket:  "o/r#1",
		Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	// The event itself is pruned; the clear must outlive it.
	if _, err := h.s.db.Exec(`DELETE FROM events WHERE kind = 'ticket.needs-human' AND ticket = ?`, "o/r#1"); err != nil {
		t.Fatal(err)
	}
	items, err := h.s.NeedsHuman()
	if err != nil {
		t.Fatal(err)
	}
	var otherCapped bool
	for _, it := range items {
		if it.Ticket == "o/r#1" && it.Source == "Retry cap reached" {
			t.Fatalf("a cleared ticket is still listed as the cap: %+v", it)
		}
		if it.Ticket == "o/r#2" && it.Source == "Retry cap reached" {
			otherCapped = true
		}
	}
	if !otherCapped {
		t.Fatal("another ticket must stay at the cap")
	}
	h.clk.advance(time.Second)
	code, out := h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("after Needs Human the count must restart: %d %v", code, out)
	}
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
		t.Fatalf("finish restarted run: %d %v", c, o)
	}
	h.clk.advance(time.Second)
	code, out = h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(2) {
		t.Fatalf("a failure after the clear must count again: %d %v", code, out)
	}
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
		t.Fatalf("finish second run: %d %v", c, o)
	}
	if code, out = h.startRun(sw, "o/r#1"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("the cap must apply to failures after the clear: %d %v", code, out)
	}
	if code, out = h.startRun(sw, "o/r#2"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("another ticket must stay capped: %d %v", code, out)
	}
}

func TestNeedsHumanClearMatchesTheTicketWhateverItsCase(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "Acme/API#1", 2)
	if code, out := h.startRun(sw, "acme/api#1"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("a different spelling is still the same Ticket: %d %v", code, out)
	}
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw, Ticket: "acme/api#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	code, out := h.startRun(sw, "Acme/API#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("the clear must cover the other spelling: %d %v", code, out)
	}
}

func TestNeedsHumanReportClosesTheStreakWhateverTheSweep(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "o/r#1", 2)
	// The report is what closes the streak. A Sweep id the ledger does not
	// know still means the card was in Needs Human.
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: "sw_missing", Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := h.startRun(sw, "o/r#1"); code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("a Needs Human report must close the streak: %d %v", code, out)
	}
}

func TestNeedsHumanReportClosesFailuresRecordedOnALaterSweep(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 3 })
	sw1 := h.sweep()
	if c, o := h.call("POST", "/sweeps/"+sw1+"/finish", api.SweepFinishRequest{Status: "finished"}); c != 200 {
		t.Fatalf("finish sweep: %d %v", c, o)
	}
	sw2 := h.sweep()
	failN(h, sw2, "o/r#1", 3)
	// The failures sit on a Sweep recorded after the one that reports the
	// column, in the same second. The card was in Needs Human. The streak closes.
	if _, err := h.s.db.Exec(`UPDATE sweeps SET started_at = (SELECT started_at FROM sweeps WHERE id = ?) WHERE id = ?`, sw1, sw2); err != nil {
		t.Fatal(err)
	}
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw1, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	if code, out := h.startRun(sw2, "o/r#1"); code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("Needs Human must close failures stored under a later Sweep: %d %v", code, out)
	}
}

func TestRunningSweepClosesFailuresStoredUnderALaterSweep(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw1 := h.sweep()
	failN(h, sw1, "o/r#1", 2)
	if c, o := h.call("POST", "/sweeps/"+sw1+"/finish", api.SweepFinishRequest{Status: "finished"}); c != 200 {
		t.Fatalf("finish sweep: %d %v", c, o)
	}
	h.clk.advance(time.Second)
	sw2 := h.sweep()
	// The failures sit on a Sweep whose clock is ahead of the one reporting
	// the column. A report that only walked Sweeps by start time would leave
	// them in the streak.
	if _, err := h.s.db.Exec(`INSERT INTO sweeps(id, started_at, status, lease_expires_at) VALUES ('sw_later', ?, 'finished', ?)`,
		h.clk.now().Unix()+3600, h.clk.now().Unix()+3600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.db.Exec(`UPDATE runs SET sweep_id = 'sw_later' WHERE lower(ticket) = lower(?)`, "o/r#1"); err != nil {
		t.Fatal(err)
	}
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw2, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	code, out := h.startRun(sw2, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("the running Sweep must close the streak: %d %v", code, out)
	}
}

func TestNeedsHumanPageGroupsACappedTicketWhateverItsCase(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "Acme/API#1", 1)
	failN(h, sw, "acme/api#1", 1)
	items, err := h.s.NeedsHuman()
	if err != nil {
		t.Fatal(err)
	}
	var capped int
	for _, it := range items {
		if it.Source == "Retry cap reached" && (it.Ticket == "Acme/API#1" || it.Ticket == "acme/api#1") {
			capped++
			if it.Count != 2 || it.Reason != "boom" {
				t.Fatalf("%+v", it)
			}
		}
	}
	if capped != 1 {
		t.Fatalf("the two spellings are one Ticket: %+v", items)
	}
}

func TestClearCountsAFailureInTheSameSecond(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "o/r#1", 2)
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	code, out := h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("same-second restart: %d %v", code, out)
	}
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
		t.Fatalf("finish: %d %v", c, o)
	}
	code, out = h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(2) {
		t.Fatalf("a same-second failure after the clear must count: %d %v", code, out)
	}
}

func TestRunThatFailsAfterNeedsHumanStillCounts(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "o/r#1", 1)
	code, out := h.startRun(sw, "o/r#1")
	if code != 201 {
		t.Fatalf("in flight: %d %v", code, out)
	}
	id := out["id"].(string)
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	if c, o := h.call("POST", "/runs/"+id+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
		t.Fatalf("finish: %d %v", c, o)
	}
	code, out = h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(2) {
		t.Fatalf("a failure that finishes after the report must count: %d %v", code, out)
	}
}

func TestLaterNeedsHumanReportClosesFailuresSinceThePreviousOne(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 3 })
	sw1 := h.sweep()
	failN(h, sw1, "o/r#1", 2)
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw1, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	if c, o := h.call("POST", "/sweeps/"+sw1+"/finish", api.SweepFinishRequest{Status: "finished"}); c != 200 {
		t.Fatalf("finish sweep: %d %v", c, o)
	}
	h.clk.advance(time.Second)
	sw2 := h.sweep()
	code, out := h.startRun(sw2, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("after the clear: %d %v", code, out)
	}
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "boom"}); c != 200 {
		t.Fatalf("finish: %d %v", c, o)
	}
	h.clk.advance(time.Second)
	if err := h.s.AddEvent("runner", api.EventRequest{
		Kind: "ticket.needs-human", SweepID: sw1, Ticket: "o/r#1", Message: "the card is in Needs Human",
	}); err != nil {
		t.Fatal(err)
	}
	code, out = h.startRun(sw2, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("a later Needs Human report must close the failures stored since the previous one: %d %v", code, out)
	}
}

func TestBackfillClearsFromExistingNeedsHumanEvents(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	sw := h.sweep()
	failN(h, sw, "o/r#1", 2)
	failN(h, sw, "o/r#2", 2)
	at := h.clk.now().Unix()
	if _, err := h.s.db.Exec(`INSERT INTO events(at, kind, actor, sweep_id, ticket, message, data) VALUES (?, 'ticket.needs-human', 'runner', ?, 'o/r#1', 'the card is in Needs Human', '{}')`, at, sw); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.db.Exec(`INSERT INTO retry_clears(ticket, cleared_at, after_rowid)
		SELECT latest.ticket, latest.at,
		       COALESCE((SELECT max(r.rowid) FROM runs r
		                 WHERE r.ticket = latest.ticket AND r.started_at <= latest.at), 0)
		FROM (
		    SELECT ticket, max(at) AS at FROM events
		    WHERE kind = 'ticket.needs-human' AND ticket IS NOT NULL AND ticket != ''
		    GROUP BY ticket
		) AS latest`); err != nil {
		t.Fatal(err)
	}
	code, out := h.startRun(sw, "o/r#1")
	if code != 201 || out["attempt"] != float64(1) {
		t.Fatalf("backfill must close the streak: %d %v", code, out)
	}
	if code, out = h.startRun(sw, "o/r#2"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("a ticket with no report must stay capped: %d %v", code, out)
	}
}

func TestPMReadsPastTheRetryCap(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) {
		c.RetryLimit = 1
		c.EnabledAgents = append(c.EnabledAgents, "pm")
	})
	sw := h.sweep()
	failN(h, sw, "o/r#1", 1)
	if code, out := h.startRun(sw, "o/r#1"); code != 409 || out["reason"] != api.ReasonRetryCap {
		t.Fatalf("implementation stays capped: %d %v", code, out)
	}
	pm := runReq(sw, "o/r#1")
	pm.Agent = "pm"
	code, out := h.call("POST", "/runs", pm)
	if code != 201 {
		t.Fatalf("PM must read the Ticket with no retry cap: %d %v", code, out)
	}
	if c, o := h.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "sandbox"}); c != 200 {
		t.Fatalf("finish PM: %d %v", c, o)
	}
	// A failed PM run still does not cap the next PM read.
	if code, out = h.call("POST", "/runs", pm); code != 201 {
		t.Fatalf("second PM read: %d %v", code, out)
	}
}

func TestCancelledRunsDoNotCountAsFailures(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 1 })
	sw := h.sweep()
	_, r := h.startRun(sw, "o/r#1")
	h.call("POST", "/runs/"+r["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunCancelled})
	if code, _ := h.startRun(sw, "o/r#1"); code != 201 {
		t.Fatal("a cancelled Run is not a failed attempt")
	}
}

func TestHeartbeatKeepsRunAndSweepAliveAndSilenceAbandons(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	sw := h.sweep()
	_, r := h.startRun(sw, "o/r#1")
	id := r["id"].(string)

	for i := 0; i < 6; i++ { // 6 x 100 s: far past one lease, kept alive by heartbeats
		h.clk.advance(100 * time.Second)
		if code, out := h.call("POST", "/runs/"+id+"/heartbeat", nil); code != 200 {
			t.Fatalf("heartbeat %d: %d %v", i, code, out)
		}
	}
	if code, _ := h.call("POST", "/sweeps", nil); code != 409 {
		t.Fatal("run heartbeats must also keep the Sweep lease")
	}

	// Silence for longer than the lease: abandoned.
	h.clk.advance(api.RunLease + time.Second)
	code, out := h.call("POST", "/runs/"+id+"/heartbeat", nil)
	if code != 409 || out["error"] != api.ErrRunAbandoned {
		t.Fatalf("late heartbeat: %d %v", code, out)
	}
	var st string
	_ = h.s.db.QueryRow(`SELECT status FROM runs WHERE id = ?`, id).Scan(&st)
	if st != "abandoned" {
		t.Fatalf("status %q", st)
	}
	// The Ticket claim is released and the abandonment counts as a failed attempt.
	h.call("POST", "/sweeps/"+sw+"/heartbeat", nil) // the Sweep may have lapsed too; take a fresh one
	sw2 := sw
	if c, o := h.call("POST", "/sweeps", nil); c == 201 {
		sw2 = o["id"].(string)
	}
	code, out = h.startRun(sw2, "o/r#1")
	if code != 201 || out["attempt"] != float64(2) {
		t.Fatalf("restart after abandonment: %d %v", code, out)
	}
	if code, _ := h.call("POST", "/runs/nope/heartbeat", nil); code != 404 {
		t.Fatal("unknown run")
	}
}

func TestFinishRecordsUsageIsIdempotentAndHandlesAbandonedRuns(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	sw := h.sweep()
	_, r := h.startRun(sw, "o/r#1")
	id := r["id"].(string)
	exit := 0
	fin := api.RunFinishRequest{Status: api.RunSucceeded, ExitCode: &exit, TokensIn: 1000, TokensOut: 200, TokensCached: 50,
		USDEstimated: 0.42, Measured: true, PriceVersion: 3, LogPath: "/logs/run.jsonl"}
	if code, out := h.call("POST", "/runs/"+id+"/finish", fin); code != 200 {
		t.Fatalf("finish: %d %v", code, out)
	}
	var in, out_, cached int64
	var usd float64
	var measured int
	var pv int
	_ = h.s.db.QueryRow(`SELECT tokens_in, tokens_out, tokens_cached, usd_estimated, measured, price_version FROM run_usage WHERE run_id = ?`, id).
		Scan(&in, &out_, &cached, &usd, &measured, &pv)
	if in != 1000 || out_ != 200 || cached != 50 || usd != 0.42 || measured != 1 || pv != 3 {
		t.Fatalf("usage: %d %d %d %v %d %d", in, out_, cached, usd, measured, pv)
	}
	if code, _ := h.call("POST", "/runs/"+id+"/finish", fin); code != 200 {
		t.Fatal("a retried finish must be accepted")
	}
	if code, out := h.call("POST", "/runs/"+id+"/finish", api.RunFinishRequest{Status: api.RunFailed}); code != 409 {
		t.Fatalf("a different status must conflict: %d %v", code, out)
	}
	if code, _ := h.call("POST", "/runs/"+id+"/heartbeat", nil); code != 409 {
		t.Fatal("a finished Run cannot heartbeat")
	}

	// A Run abandoned by the Hub that later reports in still has its cost recorded.
	_, r2 := h.startRun(sw, "o/r#2")
	id2 := r2["id"].(string)
	h.clk.advance(api.RunLease + time.Second)
	h.s.ExpireLeases()
	code, o := h.call("POST", "/runs/"+id2+"/finish", api.RunFinishRequest{Status: api.RunSucceeded, TokensIn: 7, USDEstimated: 0.1, Measured: true})
	if code != 409 || o["error"] != api.ErrRunAbandoned {
		t.Fatalf("finish of abandoned: %d %v", code, o)
	}
	var tin int64
	_ = h.s.db.QueryRow(`SELECT tokens_in FROM run_usage WHERE run_id = ?`, id2).Scan(&tin)
	if tin != 7 {
		t.Fatal("usage of an abandoned Run must still be recorded")
	}
	var st string
	_ = h.s.db.QueryRow(`SELECT status FROM runs WHERE id = ?`, id2).Scan(&st)
	if st != "abandoned" {
		t.Fatalf("abandoned Run changed status to %q", st)
	}
}

func TestRunStartRequiresARunningSweep(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	if code, out := h.startRun("sw_nope", "o/r#1"); code != 404 {
		t.Fatalf("unknown sweep: %d %v", code, out)
	}
	sw := h.sweep()
	h.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"})
	if code, out := h.startRun(sw, "o/r#1"); code != 409 || out["reason"] != api.ReasonSweepNotActive {
		t.Fatalf("finished sweep: %d %v", code, out)
	}
}

func TestEventsAndRunsQuery(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	sw := h.sweep()
	if code, _ := h.call("POST", "/events", api.EventRequest{Kind: "card.moved", Ticket: "o/r#1", SweepID: sw, Message: "To Do -> Ready", Data: map[string]any{"from": "To Do"}}); code != 201 {
		t.Fatal("event")
	}
	var msg, data string
	_ = h.s.db.QueryRow(`SELECT message, data FROM events WHERE kind = 'card.moved'`).Scan(&msg, &data)
	if msg != "To Do -> Ready" || !strings.Contains(data, "To Do") {
		t.Fatalf("event row: %q %q", msg, data)
	}
	for name, body := range map[string]any{
		"bad kind":    api.EventRequest{Kind: "Bad Kind"},
		"huge data":   api.EventRequest{Kind: "x", Data: map[string]any{"a": strings.Repeat("y", 9000)}},
		"unknown key": `{"kind":"x","evil":1}`,
		"not json":    `nope`,
		"trailing":    `{"kind":"x"} {"kind":"y"}`,
	} {
		if code, _ := h.call("POST", "/events", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}

	_, r := h.startRun(sw, "o/r#1")
	h.call("POST", "/runs/"+r["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "x"})
	_, r = h.startRun(sw, "o/r#1")
	code, out := h.call("GET", "/runs?ticket="+"o/r%231", nil)
	runs := out["runs"].([]any)
	if code != 200 || len(runs) != 2 {
		t.Fatalf("runs: %d %v", code, out)
	}
	first := runs[0].(map[string]any)
	if first["id"] != r["id"] || first["status"] != "running" || runs[1].(map[string]any)["status"] != "failed" {
		t.Fatalf("order/status: %v", runs)
	}
	if code, _ := h.call("GET", "/runs", nil); code != 400 {
		t.Fatal("ticket is required")
	}
	if code, out := h.call("GET", "/runs?ticket=o/r%239", nil); code != 200 || len(out["runs"].([]any)) != 0 {
		t.Fatalf("empty: %d %v", code, out)
	}
}

func TestRunnerAPIRejectsMalformedAndOversizedBodies(t *testing.T) {
	h := newHarness(t)
	if code, _ := h.call("POST", "/runs", `{"sweep_id":"x","ticket":"t","agent":"a","platform":"p","surprise":1}`); code != 400 {
		t.Fatalf("unknown field: %d", code)
	}
	if code, _ := h.call("POST", "/runs", strings.Repeat("x", 70<<10)); code != 400 {
		t.Fatalf("oversized body: %d", code)
	}
	if code, _ := h.call("POST", "/sweeps", `{"x":1}`); code != 400 {
		t.Fatalf("sweeps takes no body: %d", code)
	}
	// Errors never include internals or the secret.
	_, out := h.call("POST", "/runs", `{`)
	if b, _ := json.Marshal(out); strings.Contains(string(b), runnerSecret) {
		t.Fatal("secret in error body")
	}
}

func TestEveryRunnerRouteRequiresTheSecret(t *testing.T) {
	h := newHarness(t)
	for _, rt := range []struct{ m, p string }{
		{"GET", "/config"}, {"POST", "/sweeps"}, {"POST", "/sweeps/x/preflight"}, {"POST", "/sweeps/x/heartbeat"},
		{"POST", "/sweeps/x/finish"}, {"POST", "/runs"}, {"POST", "/runs/x/heartbeat"}, {"POST", "/runs/x/finish"},
		{"POST", "/events"}, {"GET", "/runs?ticket=t"}, {"GET", "/health"},
	} {
		req := httptest.NewRequest(rt.m, rt.p, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		h.h.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Errorf("%s %s without a secret: %d", rt.m, rt.p, rec.Code)
		}
	}
}

// The Hub, not the Runner, decides: concurrent requests must not slip past
// the one-Run-per-Ticket rule or the concurrency limit.
func TestConcurrentRunStartsCannotBypassTheRules(t *testing.T) {
	h := newHarness(t)
	h.configure(func(c *api.ConfigBody) { c.Concurrency = 3 })
	sw := h.sweep()

	grants := func(tickets func(i int) string, n int) int {
		var wg sync.WaitGroup
		var mu sync.Mutex
		granted := 0
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				code, _ := h.startRun(sw, tickets(i))
				if code == 201 {
					mu.Lock()
					granted++
					mu.Unlock()
				}
			}(i)
		}
		wg.Wait()
		return granted
	}
	if g := grants(func(int) string { return "o/r#1" }, 20); g != 1 {
		t.Fatalf("same Ticket: %d granted, want 1", g)
	}
	// 1 is running; limit 3 leaves room for exactly 2 more among 20 different Tickets.
	if g := grants(func(i int) string { return fmt.Sprintf("o/r#%d", 100+i) }, 20); g != 2 {
		t.Fatalf("concurrency limit: %d granted, want 2", g)
	}
	var running int
	_ = h.s.db.QueryRow(`SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&running)
	if running != 3 {
		t.Fatalf("running = %d, want 3", running)
	}
}

func TestExpireLeasesIsIdempotent(t *testing.T) {
	h := newHarness(t)
	h.configure(func(*api.ConfigBody) {})
	sw := h.sweep()
	h.startRun(sw, "o/r#1")
	h.clk.advance(api.SweepLease + time.Minute)
	s1, r1, err := h.s.ExpireLeases()
	if err != nil || s1 != 1 || r1 != 1 {
		t.Fatalf("first: %d %d %v", s1, r1, err)
	}
	s2, r2, _ := h.s.ExpireLeases()
	if s2 != 0 || r2 != 0 {
		t.Fatalf("second: %d %d", s2, r2)
	}
	var n int
	_ = h.s.db.QueryRow(`SELECT count(*) FROM events WHERE kind = 'run.abandoned'`).Scan(&n)
	if n != 1 {
		t.Fatalf("abandonment events: %d", n)
	}
}
