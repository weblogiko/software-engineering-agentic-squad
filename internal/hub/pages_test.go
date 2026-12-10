package hub

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

const xssText = `<script>alert("x")</script><img src=x onerror=alert(1)>`

// uiHarness is the ledger harness plus a UI handler with an Operator and a
// Viewer signed in.
type uiHarness struct {
	*harness
	ui       http.Handler
	op, view *http.Cookie
}

func newUIHarness(t *testing.T) *uiHarness {
	t.Helper()
	h := newHarness(t)
	if _, err := h.s.AddUser("alice", RoleOperator, goodPW); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.AddUser("vera", RoleViewer, goodPW); err != nil {
		t.Fatal(err)
	}
	ui := NewServer(h.s, quietLog(), secrets.New(runnerSecret)).UIHandler()
	u := &uiHarness{harness: h, ui: ui}
	u.op = sessionCookieOf(login(t, ui, "alice", goodPW))
	u.view = sessionCookieOf(login(t, ui, "vera", goodPW))
	if u.op == nil || u.view == nil {
		t.Fatal("login failed")
	}
	h.configure(func(c *api.ConfigBody) { c.RetryLimit = 2 })
	return u
}

func (u *uiHarness) page(path string, c *http.Cookie) string {
	u.t.Helper()
	rec := get(u.ui, path, c)
	if rec.Code != http.StatusOK {
		u.t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func noRawHTML(t *testing.T, body string) {
	t.Helper()
	for _, bad := range []string{"<script>alert", "<img src=x", "onerror=alert(1)>"} {
		if strings.Contains(body, bad) {
			t.Fatalf("untrusted text rendered unescaped (%q) in: %s", bad, body)
		}
	}
}

func TestPagesRequireLogin(t *testing.T) {
	u := newUIHarness(t)
	for _, p := range []string{"/", "/activity", "/costs", "/status", "/config"} {
		rec := get(u.ui, p)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
			t.Errorf("%s anonymous: %d", p, rec.Code)
		}
	}
	rec := post(u.ui, "/pause", url.Values{"action": {"pause"}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("anonymous pause: %d", rec.Code)
	}
	if p, _ := u.s.Paused(); p {
		t.Fatal("anonymous request paused the Hub")
	}
}

func TestEmptyStates(t *testing.T) {
	u := newUIHarness(t)
	for path, want := range map[string]string{
		"/":         "Nothing needs a human",
		"/activity": "No Sweeps yet",
		"/costs":    "No Runs in this period",
		"/status":   "No pre-flight checks recorded yet",
		"/config":   "History",
	} {
		if body := u.page(path, u.view); !strings.Contains(body, want) {
			t.Errorf("%s: missing %q", path, want)
		}
	}
}

func TestNeedsHumanDeduplicatesAndShowsFirstAndLastSeen(t *testing.T) {
	u := newUIHarness(t)
	ev := func(ticket, msg string) {
		if err := u.s.AddEvent("runner", api.EventRequest{Kind: "pr.needs-human", Ticket: ticket, Message: msg}); err != nil {
			t.Fatal(err)
		}
	}
	ev("acme/app#7", "old reason")
	u.clk.advance(time.Hour)
	ev("acme/app#7", "merge conflict")
	ev("acme/app#8", xssText)
	body := u.page("/", u.view)
	if strings.Count(body, "acme/app#7") != 1 {
		t.Fatalf("PR #7 not folded into one row: %s", body)
	}
	if !strings.Contains(body, "merge conflict") || strings.Contains(body, "old reason") {
		t.Fatalf("latest reason not shown: %s", body)
	}
	first, last := fmtTime(u.clk.now().Add(-time.Hour).Unix()), fmtTime(u.clk.now().Unix())
	if !strings.Contains(body, first) || !strings.Contains(body, last) {
		t.Fatalf("first/last seen missing (%s, %s): %s", first, last, body)
	}
	noRawHTML(t, body)
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Fatal("escaped text missing")
	}
}

func TestNeedsHumanDropsFlagsNotSeenInLatestFinishedSweep(t *testing.T) {
	u := newUIHarness(t)
	_ = u.s.AddEvent("runner", api.EventRequest{Kind: "pr.needs-human", Ticket: "acme/app#1", Message: "stale"})
	u.clk.advance(time.Hour)
	sw := u.sweep()
	_ = u.s.AddEvent("runner", api.EventRequest{Kind: "pr.needs-human", Ticket: "acme/app#2", Message: "fresh"})
	if code, out := u.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"}); code != 200 {
		t.Fatal(code, out)
	}
	body := u.page("/", u.view)
	if strings.Contains(body, "acme/app#1") || !strings.Contains(body, "acme/app#2") {
		t.Fatalf("currency window wrong: %s", body)
	}
}

func TestNeedsHumanListsRetryCapTickets(t *testing.T) {
	u := newUIHarness(t)
	sw := u.sweep()
	failN(u.harness, sw, "T-1", 2) // retry limit is 2
	failN(u.harness, sw, "T-2", 1) // below the cap
	_, out := u.startRun(sw, "T-3")
	u.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: xssText})
	_, out = u.startRun(sw, "T-3")
	u.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: xssText})
	body := u.page("/", u.view)
	if !strings.Contains(body, "T-1") || !strings.Contains(body, "Retry cap reached") || !strings.Contains(body, "boom") {
		t.Fatalf("capped ticket missing: %s", body)
	}
	if strings.Contains(body, "T-2") {
		t.Fatal("ticket below the cap listed")
	}
	noRawHTML(t, body)
}

func TestNeedsHumanDoesNotListPMFailuresAsTheRetryCap(t *testing.T) {
	u := newUIHarness(t)
	u.configure(func(c *api.ConfigBody) {
		c.RetryLimit = 1
		c.EnabledAgents = append(c.EnabledAgents, "pm")
	})
	sw := u.sweep()
	failN(u.harness, sw, "T-impl", 1)
	pm := runReq(sw, "T-pm")
	pm.Agent = "pm"
	code, out := u.call("POST", "/runs", pm)
	if code != 201 {
		t.Fatal(code, out)
	}
	u.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "sandbox"})
	body := u.page("/", u.view)
	if !strings.Contains(body, "T-impl") || !strings.Contains(body, "Retry cap reached") {
		t.Fatalf("implementation cap missing: %s", body)
	}
	if strings.Contains(body, "T-pm") {
		t.Fatalf("a PM failure was listed as the retry cap: %s", body)
	}
}

func TestActivityShowsRunsAndPaginatesWithinBounds(t *testing.T) {
	u := newUIHarness(t)
	sw := u.sweep()
	for i := 0; i < activityPage+5; i++ {
		u.clk.advance(time.Second)
		code, out := u.startRun(sw, fmt.Sprintf("T-%03d", i))
		if code != 201 {
			t.Fatal(code, out)
		}
		status, errText := api.RunSucceeded, ""
		if i == activityPage+4 {
			status, errText = api.RunFailed, xssText
		}
		u.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: status, Error: errText})
	}
	p1 := u.page("/activity", u.view)
	if strings.Count(p1, "T-0") != activityPage {
		t.Fatalf("page 1 rows: %d", strings.Count(p1, "T-0"))
	}
	if !strings.Contains(p1, "T-029") || strings.Contains(p1, "T-004") || !strings.Contains(p1, `href="/activity?page=2"`) {
		t.Fatalf("page 1 content: %s", p1)
	}
	noRawHTML(t, p1)
	p2 := u.page("/activity?page=2", u.view)
	if strings.Count(p2, "T-0") != 5 || !strings.Contains(p2, "T-004") || strings.Contains(p2, `page=3`) || !strings.Contains(p2, `href="/activity?page=1"`) {
		t.Fatalf("page 2: %s", p2)
	}
	for _, bad := range []string{"0", "-5", "abc", "99999999999999999999", "1000000"} {
		rec := get(u.ui, "/activity?page="+bad, u.view)
		if rec.Code != http.StatusOK {
			t.Errorf("page=%s: %d", bad, rec.Code)
		}
	}
	if body := u.page("/activity?page=1000000", u.view); !strings.Contains(body, "Page 1000") {
		t.Error("page not clamped")
	}
}

func TestActivityClipsLongErrors(t *testing.T) {
	u := newUIHarness(t)
	sw := u.sweep()
	_, out := u.startRun(sw, "T-1")
	u.call("POST", "/runs/"+out["id"].(string)+"/finish", api.RunFinishRequest{Status: api.RunFailed, Error: "short"})
	// The API caps messages, so write an oversized one straight to the ledger.
	if _, err := u.s.db.Exec(`UPDATE runs SET error = ?`, strings.Repeat("x", 5000)); err != nil {
		t.Fatal(err)
	}
	body := u.page("/activity", u.view)
	if strings.Contains(body, strings.Repeat("x", maxFieldRunes+1)) || !strings.Contains(body, "…") {
		t.Fatal("error not bounded")
	}
}

func TestCostsBucketsBudgetAndUnmeasured(t *testing.T) {
	u := newUIHarness(t)
	u.configure(func(c *api.ConfigBody) { c.BudgetDailyUSD = 5 })
	sw := u.sweep()
	run := func(ticket string, req api.RunFinishRequest) {
		_, out := u.startRun(sw, ticket)
		if c, o := u.call("POST", "/runs/"+out["id"].(string)+"/finish", req); c != 200 {
			t.Fatal(c, o)
		}
	}
	run("T-1", api.RunFinishRequest{Status: api.RunSucceeded, TokensIn: 1000, TokensOut: 200, TokensCached: 50, USDEstimated: 1.5, Measured: true})
	run("T-2", api.RunFinishRequest{Status: api.RunSucceeded}) // no usage
	body := u.page("/costs", u.view)
	for _, want := range []string{"1.5000 USD", "5.0000 USD", "implementation-go", "<td>1000</td>", "<td>200</td>", "<td>50</td>", "Unmeasured"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q: %s", want, body)
		}
	}
	// One unmeasured Run in the Agent row.
	if !strings.Contains(body, "<td>2</td><td>1000</td><td>200</td><td>50</td><td>1</td>") {
		t.Errorf("unmeasured bucket wrong: %s", body)
	}
	if !strings.Contains(body, fmt.Sprintf("<td>%s</td>", u.clk.now().UTC().Format("2006-01-02"))) {
		t.Error("per-day row missing")
	}
	u.configure(func(c *api.ConfigBody) { c.BudgetDailyUSD = 0 })
	if !strings.Contains(u.page("/costs", u.view), "no daily budget") {
		t.Error("no-budget text missing")
	}
}

func TestHealthShowsChecksLeaseAndEscapesDetail(t *testing.T) {
	u := newUIHarness(t)
	sw := u.sweep()
	checks := []api.Check{
		{Name: "repo access", Status: api.CheckOK, Repo: "acme/app", Detail: "fine"},
		{Name: xssText, Status: api.CheckFail, Detail: xssText},
	}
	if code, out := u.call("POST", "/sweeps/"+sw+"/preflight", api.PreflightRequest{Checks: checks}); code != 200 {
		t.Fatal(code, out)
	}
	body := u.page("/status", u.view)
	for _, want := range []string{"repo access", "acme/app", "alive, expires", "not paused", "Only an Operator can pause"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	noRawHTML(t, body)
	u.clk.advance(api.SweepLease + time.Minute)
	if !strings.Contains(u.page("/status", u.view), "EXPIRED") {
		t.Error("lapsed lease not flagged")
	}
}

func TestPauseIsOperatorOnlyAuditedAndStopsNewSweeps(t *testing.T) {
	u := newUIHarness(t)
	form := url.Values{"action": {"pause"}}

	rec := post(u.ui, "/pause", form, nil, u.view)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer pause: %d", rec.Code)
	}
	if p, _ := u.s.Paused(); p {
		t.Fatal("viewer paused the Hub")
	}
	if strings.Contains(u.page("/status", u.view), `action="/pause"`) {
		t.Error("viewer sees the pause form")
	}

	// CSRF: cross-site posts are refused even for an Operator.
	if rec := post(u.ui, "/pause", form, map[string]string{"Sec-Fetch-Site": "cross-site"}, u.op); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site pause: %d", rec.Code)
	}
	if rec := post(u.ui, "/pause", form, map[string]string{"Origin": "https://evil.test"}, u.op); rec.Code != http.StatusForbidden {
		t.Fatalf("foreign origin pause: %d", rec.Code)
	}
	if rec := post(u.ui, "/pause", url.Values{"action": {"bogus"}}, nil, u.op); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad action: %d", rec.Code)
	}
	if p, _ := u.s.Paused(); p {
		t.Fatal("refused requests paused the Hub")
	}

	// A Run in flight survives the Pause.
	sw := u.sweep()
	_, run := u.startRun(sw, "T-1")

	if rec := post(u.ui, "/pause", form, nil, u.op); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/status" {
		t.Fatalf("operator pause: %d", rec.Code)
	}
	if p, _ := u.s.Paused(); !p {
		t.Fatal("not paused")
	}
	var actor, msg string
	if err := u.s.db.QueryRow(`SELECT actor, message FROM events WHERE kind = 'pause.changed' ORDER BY id DESC LIMIT 1`).Scan(&actor, &msg); err != nil || actor != "alice" || msg != "paused=1" {
		t.Fatalf("audit event: %v %q %q", err, actor, msg)
	}
	body := u.page("/status", u.view)
	if !strings.Contains(body, "PAUSED by alice") || !strings.Contains(u.page("/", u.view), "The Hub is paused") {
		t.Fatal("pause state not shown")
	}
	if code, _ := u.call("POST", "/runs/"+run["id"].(string)+"/heartbeat", nil); code != 200 {
		t.Fatalf("in-flight Run stopped by Pause: %d", code)
	}
	u.call("POST", "/sweeps/"+sw+"/finish", api.SweepFinishRequest{Status: "finished"})
	if code, _ := u.call("POST", "/sweeps", nil); code == 201 {
		t.Fatal("a Sweep started while paused")
	}

	if rec := post(u.ui, "/pause", url.Values{"action": {"resume"}}, nil, u.op); rec.Code != http.StatusSeeOther {
		t.Fatalf("resume: %d", rec.Code)
	}
	if code, _ := u.call("POST", "/sweeps", nil); code != 201 {
		t.Fatalf("Sweep refused after resume: %d", code)
	}
}

func TestConfigShowsHistoryAndOldVersions(t *testing.T) {
	u := newUIHarness(t)
	if _, err := u.s.AddConfigVersion(api.ConfigBody{Concurrency: 3, RetryLimit: 4, EnabledAgents: []string{}, Repos: []api.RepoRef{}}, "bob", xssText); err != nil {
		t.Fatal(err)
	}
	body := u.page("/config", u.view)
	if !strings.Contains(body, "(active)") || !strings.Contains(body, "&#34;concurrency&#34;: 3") || !strings.Contains(body, "bob") {
		t.Fatalf("active version missing: %s", body)
	}
	noRawHTML(t, body)
	old := u.page("/config?version=1", u.view)
	if strings.Contains(old, "(active)") || !strings.Contains(old, "Version 1") {
		t.Fatalf("old version: %s", old)
	}
	if rec := get(u.ui, "/config?version=99999", u.view); rec.Code != http.StatusOK {
		t.Fatalf("unknown version: %d", rec.Code)
	}
	if rec := get(u.ui, "/config?version=abc", u.view); rec.Code != http.StatusOK {
		t.Fatalf("bad version: %d", rec.Code)
	}
}

func TestClip(t *testing.T) {
	if got := clip("a\x00b\n\n  c\x07", 10); got != "ab c" {
		t.Errorf("clip: %q", got)
	}
	if got := clip(strings.Repeat("é", 10), 4); got != "éééé…" {
		t.Errorf("clip runes: %q", got)
	}
	if got := clip("a\xffb", 10); got != "ab" {
		t.Errorf("clip invalid utf8: %q", got)
	}
}
