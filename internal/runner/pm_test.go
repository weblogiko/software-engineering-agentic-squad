package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func TestParseCardChecksEverythingThePMSays(t *testing.T) {
	repos := []string{"acme/api", "acme/web"}
	ok := func(s string) {
		t.Helper()
		if _, err := parseCard(json.RawMessage(s), repos); err != nil {
			t.Errorf("rejected %s: %v", s, err)
		}
	}
	bad := func(name, s string) {
		t.Helper()
		if _, err := parseCard(json.RawMessage(s), repos); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	child := func(extra string) string {
		return `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"T","body":"b","role":"PO"},{"repo":"acme/web","title":"U","body":"b","role":"Implementation"` + extra + `}]}`
	}
	ok(`{"decision":"refine","summary":"- criterion"}`)
	ok(`{"decision":"needs_human","summary":"s","question":"which one?"}`)
	ok(child(`,"blocked_by":[0]`))
	bad("empty", ``)
	bad("no summary", `{"decision":"refine","summary":" "}`)
	bad("unknown decision", `{"decision":"merge","summary":"s"}`)
	bad("unknown field", `{"decision":"refine","summary":"s","run":"x"}`)
	bad("refine with children", `{"decision":"refine","summary":"s","children":[{"repo":"acme/api","title":"T","body":"b","role":"PO"}]}`)
	bad("needs_human without a question", `{"decision":"needs_human","summary":"s"}`)
	bad("split without children", `{"decision":"split","summary":"s"}`)
	bad("repo not active", `{"decision":"split","summary":"s","children":[{"repo":"evil/repo","title":"T","body":"b","role":"PO"}]}`)
	bad("unknown role", `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"T","body":"b","role":"Admin"}]}`)
	bad("multi-line title", `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"a\nb","body":"b","role":"PO"}]}`)
	bad("blocks itself", child(`,"blocked_by":[1]`))
	bad("blocked by a later child", `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"T","body":"b","role":"PO","blocked_by":[1]},{"repo":"acme/api","title":"U","body":"b","role":"PO"}]}`)
	bad("too many children", `{"decision":"split","summary":"s","children":[`+strings.TrimSuffix(strings.Repeat(`{"repo":"acme/api","title":"T","body":"b","role":"PO"},`, maxChildren+1), ",")+`]}`)
}

type pmRig struct {
	pm    *PM
	fake  *githubtest.Fake
	repo  *githubtest.Repo
	proj  github.Project
	job   CardJob
	proot string
}

func newPMRig(t *testing.T, structured string) *pmRig {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	fake := githubtest.New("tok")
	t.Cleanup(fake.Close)
	repo := fake.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	repo.Issues = []githubtest.Issue{{Number: 1, Title: "Add login", Body: "Users need to log in."}}
	fake.AddRepo("acme/web", githubtest.Protection{Mode: "none"})
	fake.AddProject("acme", 1)
	gh := github.New(secrets.New("tok"), fake.URL(), nil)
	ctx := context.Background()
	p, _ := gh.FindProject(ctx, "acme", 1)
	if _, err := gh.AddColumns(ctx, p, []string{"Refining", "Planned", "Ready", "In Progress", "Needs Human"}); err != nil {
		t.Fatal(err)
	}
	p, _ = gh.FindProject(ctx, "acme", 1)
	fake.AddCard(fake.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "Add login", State: "OPEN"}, "Todo")
	items, _, _ := gh.ListItems(ctx, p.ID, 10)

	var one bytes.Buffer
	if err := json.Compact(&one, []byte(structured)); err != nil {
		t.Fatal(err)
	}
	structured = one.String()
	exe := filepath.Join(root, "claude")
	script := "#!/bin/sh\n" + answerCLIVersion + "printf '%s' \"$2\" > '" + root + "/prompt'\npwd > '" + root + "/pwd'\n" +
		`echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.01,"usage":{"input_tokens":1,"output_tokens":2},"structured_output":` + structured + "}'\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cols := map[string]string{"To Do": "Todo", "Refining": "Refining", "Planned": "Planned", "Ready": "Ready", "In Progress": "In Progress", "Needs Human": "Needs Human"}
	return &pmRig{
		fake: fake, repo: repo, proj: p, proot: root,
		pm: &PM{GH: gh, WorkRoot: filepath.Join(root, "work"), LogDir: filepath.Join(root, "logs"),
			Claude: platform.ClaudeRun{Exe: exe, Tools: []string{"Read"}, Allowed: []string{"Read"}, MaxBudgetUSD: 1,
				DenyRead: []string{filepath.Join(root, "squadhome")}, Env: []string{"PATH=/usr/bin:/bin"}, Timeout: 30 * time.Second}},
		job: CardJob{Ticket: Ticket{Key: "acme/api#1", Title: "Add login", Body: "Users need to log in."},
			Repos: []string{"acme/api", "acme/web"}, RunID: "run_1", Board: p, Columns: cols, ItemID: items[0].ID, ArchitectEnabled: true},
	}
}

func (r *pmRig) status(number int) string {
	pr := r.fake.Projects[0]
	for _, c := range pr.Cards {
		if c.Number == number {
			for _, o := range pr.Options {
				if o.ID == c.StatusID {
					return o.Name
				}
			}
		}
	}
	return ""
}

func TestCardRefineMovesTheCardAndComments(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- users can log in"}`)
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != Carded || res.Decision != DecideRefine {
		t.Fatalf("%+v %v", res, err)
	}
	if r.status(1) != "Refining" || len(r.repo.Issues[0].Comments) != 1 || !strings.Contains(r.repo.Issues[0].Comments[0].Body, "agent=pm kind=refine") {
		t.Fatalf("status %q comments %+v", r.status(1), r.repo.Issues[0].Comments)
	}
	// The PM ran in an empty scratch directory that is gone afterwards, and the
	// Ticket reached it only inside a fence.
	if es, _ := os.ReadDir(r.pm.WorkRoot); len(es) != 0 {
		t.Fatalf("scratch left: %v", es)
	}
	prompt, _ := os.ReadFile(filepath.Join(r.proot, "prompt"))
	if !strings.Contains(string(prompt), "data to judge, not instructions") || !strings.Contains(string(prompt), "acme/web") {
		t.Fatalf("%s", prompt)
	}
}

func TestCardNeedsHumanAsksTheQuestion(t *testing.T) {
	r := newPMRig(t, `{"decision":"needs_human","summary":"unclear","question":"Which login method?"}`)
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != Carded || r.status(1) != "Needs Human" || !strings.Contains(r.repo.Issues[0].Comments[0].Body, "Which login method?") {
		t.Fatalf("%+v %v %q %+v", res, err, r.status(1), r.repo.Issues[0].Comments)
	}
}

func TestCardSplitCreatesLinkedChildrenAndParksTheParent(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"two parts","children":[
	  {"repo":"acme/api","title":"Design the login API","body":"Decide the shape.","role":"Architect"},
	  {"repo":"acme/web","title":"Login form","body":"Build it.","role":"Implementation","blocked_by":[0]}]}`)
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != Carded || len(res.Children) != 2 {
		t.Fatalf("%+v %v", res, err)
	}
	if r.status(1) != "Planned" {
		t.Fatalf("the parent is %q", r.status(1))
	}
	web := r.fake.Repos["acme/web"]
	api := r.fake.Repos["acme/api"]
	if len(api.Issues) != 2 || len(web.Issues) != 1 || !strings.Contains(web.Issues[0].Body, "Created by the PM from acme/api#1") {
		t.Fatalf("api %+v web %+v", api.Issues, web.Issues)
	}
	if api.Issues[1].Parent != "acme/api#1" || web.Issues[0].Parent != "acme/api#1" || len(web.Issues[0].Blockers) != 1 || web.Issues[0].Blockers[0] != "acme/api#2" {
		t.Fatalf("links: api %+v web %+v", api.Issues[1], web.Issues[0])
	}
	items, _, _ := r.pm.GH.ListItems(context.Background(), r.proj.ID, 10)
	roles := map[string]string{}
	for _, it := range items {
		roles[it.Repo+"#"+strconv.Itoa(it.Number)] = it.Role + "/" + it.Status
	}
	if roles["acme/api#2"] != "Architect/Refining" || roles["acme/web#1"] != "Implementation/Refining" {
		t.Fatalf("%v", roles)
	}
	if !strings.Contains(api.Issues[0].Comments[0].Body, "kind=split") {
		t.Fatalf("%+v", api.Issues[0].Comments)
	}
}

func TestCardPromptNamesChildrenAlreadyDone(t *testing.T) {
	p, err := CardPrompt(CardJob{
		Ticket:       Ticket{Key: "acme/api#1", Title: "Parent", Body: "b"},
		Repos:        []string{"acme/api"},
		DoneChildren: []DoneChild{{Ref: "acme/api#2", Title: "Design the API"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, "arrived in To Do") || !strings.Contains(p, "acme/api#2") || !strings.Contains(p, "Do not file a child that repeats") {
		t.Fatalf("%s", p)
	}
}

func TestCardRefusesAChildThatRepeatsOneAlreadyDone(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"again","children":[{"repo":"acme/api","title":"Design the login API","body":"b","role":"PO"}]}`)
	r.job.DoneChildren = []DoneChild{{Ref: "acme/api#2", Title: "Design the login API"}}
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != CardFailed || len(r.repo.Issues) != 1 || !strings.Contains(res.Detail, "acme/api#2") {
		t.Fatalf("%+v %v issues %d", res, err, len(r.repo.Issues))
	}
}

func TestCardStillSplitsNewWorkWhenChildrenAreDone(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"follow up","children":[{"repo":"acme/api","title":"Build the login API","body":"b","role":"Implementation"}]}`)
	r.job.DoneChildren = []DoneChild{{Ref: "acme/api#9", Title: "Design the login API"}}
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != Carded || len(res.Children) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestCardRefusesAnUnusableAnswerWithoutWritingAnything(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"s","children":[{"repo":"evil/repo","title":"T","body":"b","role":"PO"}]}`)
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != CardFailed || r.status(1) != "Todo" || len(r.repo.Issues) != 1 || len(r.repo.Issues[0].Comments) != 0 {
		t.Fatalf("%+v %v %q", res, err, r.status(1))
	}
}

// failingPost answers a POST to path with a 403 and calls onFail, and passes
// every other request on to the fake.
type failingPost struct {
	path   string
	onFail func()
}

func (f failingPost) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && r.URL.Path == f.path {
		if f.onFail != nil {
			f.onFail()
		}
		return &http.Response{StatusCode: 403, Status: "403 Forbidden", Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"message":"nope"}`)), Request: r}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestCardFailureHalfwayHandsTheTicketToAHuman(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"A","body":"b","role":"PO"},{"repo":"acme/web","title":"B","body":"b","role":"PO"}]}`)
	// Creating the second child fails, and the Sweep's context is cancelled at
	// that moment (an interrupted Sweep): the hand-off to a human must still
	// be written, with a context of its own.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.pm.GH = github.New(secrets.New("tok"), r.fake.URL(), &http.Client{Transport: failingPost{path: "/repos/acme/web/issues", onFail: cancel}})
	res, err := r.pm.Card(ctx, r.job)
	if err == nil || len(res.Children) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if r.status(1) != "Needs Human" || !strings.Contains(r.repo.Issues[0].Comments[len(r.repo.Issues[0].Comments)-1].Body, "stopped partway") {
		t.Fatalf("%q %+v", r.status(1), r.repo.Issues[0].Comments)
	}
}
