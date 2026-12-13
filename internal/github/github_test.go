package github_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

const tok = "ghp_fake_token_for_tests_only"

func setup(t *testing.T) (*githubtest.Fake, *github.Client) {
	t.Helper()
	f := githubtest.New(tok)
	t.Cleanup(f.Close)
	return f, github.New(secrets.New(tok), f.URL(), nil)
}

var ctx = context.Background()

func TestViewerReadsScopes(t *testing.T) {
	f, c := setup(t)
	v, err := c.Viewer(ctx)
	if err != nil || v.Login != "squad-bot" || !v.HasScopeHeader || !v.HasScope("project") || !v.HasScope("repo") || v.HasScope("admin:org") {
		t.Fatalf("%+v %v", v, err)
	}
	f.Lock()
	f.Scopes = nil // a fine-grained token sends no scope header
	f.Unlock()
	v, err = c.Viewer(ctx)
	if err != nil || v.HasScopeHeader || len(v.Scopes) != 0 {
		t.Fatalf("fine-grained: %+v %v", v, err)
	}
}

func TestBadTokenIsRejectedWithoutLeakingIt(t *testing.T) {
	f := githubtest.New(tok)
	defer f.Close()
	bad := github.New(secrets.New("ghp_wrong_token_value"), f.URL(), nil)
	_, err := bad.Viewer(ctx)
	if !errors.Is(err, github.ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "ghp_wrong_token_value") {
		t.Fatal("token in error")
	}
}

func TestTokenNeverAppearsInErrorsEvenIfGitHubEchoesIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		fmt.Fprintf(w, `{"message":"boom for %s"}`, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	}))
	defer srv.Close()
	c := github.New(secrets.New(tok), srv.URL, nil)
	_, err := c.Viewer(ctx)
	if err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("token leaked: %v", err)
	}
	_, err = c.Repo(ctx, "a/b")
	if err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("token leaked: %v", err)
	}
	// A transport error also must not contain it.
	dead := github.New(secrets.New(tok), "http://127.0.0.1:1", nil)
	if _, err := dead.Viewer(ctx); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatalf("transport error: %v", err)
	}
}

func TestRedirectsAreNeverFollowed(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	c := github.New(secrets.New(tok), srv.URL, nil)
	if _, err := c.Viewer(ctx); err == nil {
		t.Fatal("a redirect must be an error")
	}
	if hits.Load() != 0 {
		t.Fatal("the client followed a redirect carrying the token")
	}
}

func TestOnlyTheTokenIsEverSent(t *testing.T) {
	f, c := setup(t)
	f.AddProject("acme", 1)
	f.AddRepo("acme/api", githubtest.Protection{Mode: "classic", Conversation: true})
	_, _ = c.Viewer(ctx)
	_, _ = c.FindProject(ctx, "acme", 1)
	_, _ = c.Repo(ctx, "acme/api")
	if len(f.AuthSeen) != 1 || !f.AuthSeen["Bearer "+tok] {
		t.Fatalf("unexpected credentials seen: %v", f.AuthSeen)
	}
}

func TestFindProjectAndScopes(t *testing.T) {
	f, c := setup(t)
	f.AddProject("acme", 7)
	p, err := c.FindProject(ctx, "acme", 7)
	if err != nil || p.Number != 7 || p.Owner != "acme" || p.StatusFieldID == "" || len(p.Columns) != 3 || p.Columns[0].Name != "Todo" {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := c.FindProject(ctx, "acme", 8); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("missing number: %v", err)
	}
	if _, err := c.FindProject(ctx, "nobody", 1); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("missing owner: %v", err)
	}
	f.Lock()
	narrow := "repo, read:org"
	f.Scopes = &narrow
	f.Unlock()
	if _, err := c.FindProject(ctx, "acme", 7); !errors.Is(err, github.ErrInsufficientScope) {
		t.Fatalf("a token without the project scope must give ErrInsufficientScope, got %v", err)
	}
}

func TestFindProjectWithoutRoleField(t *testing.T) {
	f, c := setup(t)
	f.AddProject("acme", 1)
	p, err := c.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatalf("a Project with no Role field is still the Project: %v", err)
	}
	if p.RoleFieldID != "" || len(p.Roles) != 0 {
		t.Fatalf("Role should be absent: %+v", p)
	}
	if p.StatusFieldID == "" || p.Title != "Board" || len(p.Columns) != 3 || p.Columns[0].Name != "Todo" {
		t.Fatalf("Status should still be read: %+v", p)
	}
}

func TestProjectWithoutStatusField(t *testing.T) {
	f, c := setup(t)
	p := f.AddProject("acme", 1)
	p.NoStatus = true
	got, err := c.FindProject(ctx, "acme", 1)
	if err != nil || got.StatusFieldID != "" || len(got.Columns) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := c.AddColumns(ctx, got, []string{"Ready"}); err == nil {
		t.Fatal("must refuse without a Status field")
	}
}

func TestListItemsPaginatesAndTruncates(t *testing.T) {
	f, c := setup(t)
	p := f.AddProject("acme", 1)
	for i := 1; i <= 250; i++ {
		col := "Todo"
		if i%2 == 0 {
			col = "Done"
		}
		f.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: i, Title: fmt.Sprintf("issue %d", i), State: "OPEN"}, col)
	}
	f.AddCard(p, githubtest.Card{Type: "DRAFT_ISSUE", Title: "draft"}, "")
	proj, _ := c.FindProject(ctx, "acme", 1)

	items, more, err := c.ListItems(ctx, proj.ID, 1000)
	if err != nil || more || len(items) != 251 {
		t.Fatalf("all: %d more=%v %v", len(items), more, err)
	}
	if items[0].Repo != "acme/api" || items[0].Number != 1 || items[0].Status != "Todo" || items[1].Status != "Done" {
		t.Fatalf("item mapping: %+v %+v", items[0], items[1])
	}
	last := items[250]
	if last.Type != "DRAFT_ISSUE" || last.Status != "" || last.Repo != "" || last.Title != "draft" {
		t.Fatalf("draft: %+v", last)
	}
	items, more, err = c.ListItems(ctx, proj.ID, 120)
	if err != nil || !more || len(items) != 120 {
		t.Fatalf("truncated: %d more=%v %v", len(items), more, err)
	}
}

func TestResolveColumns(t *testing.T) {
	have := []github.StatusOption{{Name: "Todo"}, {Name: "In Progress"}, {Name: "done"}, {Name: "Extra column"}}
	stages := []string{"To Do", "Ready", "In Progress", "Done", "Needs Human"}
	m, missing := github.ResolveColumns(stages, have)
	wantMap := map[string]string{"To Do": "Todo", "In Progress": "In Progress", "Done": "done"}
	if !reflect.DeepEqual(m, wantMap) || !reflect.DeepEqual(missing, []string{"Ready", "Needs Human"}) {
		t.Fatalf("map %v missing %v", m, missing)
	}
	// An exact "To Do" wins over the alias.
	m, _ = github.ResolveColumns([]string{"To Do"}, []github.StatusOption{{Name: "Todo"}, {Name: "To Do"}})
	if m["To Do"] != "To Do" {
		t.Fatalf("exact match must win: %v", m)
	}
}

func TestAddColumnsKeepsIDsAndCardStatus(t *testing.T) {
	f, c := setup(t)
	p := f.AddProject("acme", 1)
	f.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "t", State: "OPEN"}, "In Progress")
	f.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "t", State: "OPEN"}, "Done")
	before, _ := c.FindProject(ctx, "acme", 1)
	ids := map[string]string{}
	for _, o := range before.Columns {
		ids[o.Name] = o.ID
	}

	got, err := c.AddColumns(ctx, before, []string{"Ready", "Needs Human", "Done"}) // Done already exists
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 {
		t.Fatalf("want 5 columns, got %v", got)
	}
	for _, o := range got {
		if want, ok := ids[o.Name]; ok && o.ID != want {
			t.Fatalf("column %q changed id", o.Name)
		}
	}
	items, _, _ := c.ListItems(ctx, before.ID, 10)
	if items[0].Status != "In Progress" || items[1].Status != "Done" {
		t.Fatalf("cards lost their Status: %+v", items)
	}
	// Idempotent: nothing to add changes nothing.
	after, _ := c.FindProject(ctx, "acme", 1)
	again, err := c.AddColumns(ctx, after, []string{"Ready"})
	if err != nil || len(again) != 5 {
		t.Fatalf("second run: %v %v", again, err)
	}
}

func TestAddColumnsDetectsTheWipeHazard(t *testing.T) {
	f, c := setup(t)
	p := f.AddProject("acme", 1)
	f.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "t", State: "OPEN"}, "In Progress")
	stale, _ := c.FindProject(ctx, "acme", 1)
	// Simulate stale ids (someone re-created the columns meanwhile): the server
	// would regenerate ids, which the client must report loudly.
	stale.Columns[1].ID = "opt-stale"
	_, err := c.AddColumns(ctx, stale, []string{"Ready"})
	if !errors.Is(err, github.ErrColumnIDsChanged) {
		t.Fatalf("want ErrColumnIDsChanged, got %v", err)
	}
	// And a column without an id is refused before anything is sent.
	f2, c2 := setup(t)
	f2.AddProject("acme", 1)
	proj, _ := c2.FindProject(ctx, "acme", 1)
	proj.Columns[0].ID = ""
	before := f2.RequestCount()
	if _, err := c2.AddColumns(ctx, proj, []string{"Ready"}); err == nil {
		t.Fatal("must refuse")
	}
	if f2.RequestCount() != before {
		t.Fatal("a request was sent despite the missing id")
	}
}

func TestRepoAndBranchProtection(t *testing.T) {
	f, c := setup(t)
	f.AddRepo("acme/classic", githubtest.Protection{Mode: "classic", Conversation: true})
	f.AddRepo("acme/noconv", githubtest.Protection{Mode: "classic", Conversation: false})
	f.AddRepo("acme/ruleset", githubtest.Protection{Mode: "ruleset", Conversation: true})
	f.AddRepo("acme/open", githubtest.Protection{Mode: "none"})
	f.AddRepo("acme/free", githubtest.Protection{Mode: "forbidden"})

	r, err := c.Repo(ctx, "acme/classic")
	if err != nil || r.DefaultBranch != "main" || !r.CanPush || !r.Private {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := c.Repo(ctx, "acme/missing"); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("missing repo: %v", err)
	}
	for repo, want := range map[string]github.Protection{
		"acme/classic": {State: github.Protected, ConversationResolution: true},
		"acme/noconv":  {State: github.Protected, ConversationResolution: false},
		"acme/ruleset": {State: github.Protected, ConversationResolution: true},
		"acme/open":    {State: github.Unprotected},
		"acme/free":    {State: github.Unverifiable},
	} {
		got, err := c.BranchProtection(ctx, repo, "main")
		if err != nil || got.State != want.State || got.ConversationResolution != want.ConversationResolution {
			t.Errorf("%s: %+v %v, want %+v", repo, got, err, want)
		}
	}
}

func TestPRsByHead(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.PRs = []githubtest.PR{
		{Number: 9, Head: "squad/acme-api-1", State: "MERGED"},
		{Number: 8, Head: "squad/acme-api-1", State: "OPEN"},
		{Number: 7, Head: "squad/acme-api-2", State: "CLOSED"},
		{Number: 6, Head: "feat/other", State: "MERGED"},
	}
	got, more, err := c.PRsByHead(ctx, "acme/api", "squad/acme-api-1")
	if err != nil || more || len(got) != 2 || got[0].Number != 9 || got[0].State != "MERGED" || got[0].HeadRepo != "acme/api" || got[1].State != "OPEN" {
		t.Fatalf("%+v more=%v err=%v", got, more, err)
	}
	got, _, err = c.PRsByHead(ctx, "acme/api", "squad/acme-api-2")
	if err != nil || len(got) != 1 || got[0].State != "CLOSED" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, _, err := c.PRsByHead(ctx, "acme/missing", "squad/acme-api-1"); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, _, err := c.PRsByHead(ctx, "badname", "squad/x"); err == nil {
		t.Fatal("bad name")
	}
}

func TestPRsByHeadReadsEveryPage(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.PRPage = 1
	r.PRs = []githubtest.PR{
		{Number: 1, Head: "squad/acme-api-1", State: "MERGED"},
		{Number: 2, Head: "squad/acme-api-1", State: "CLOSED"},
		{Number: 3, Head: "squad/acme-api-1", State: "OPEN"},
		{Number: 4, Head: "other", State: "MERGED"},
	}
	got, more, err := c.PRsByHead(ctx, "acme/api", "squad/acme-api-1")
	if err != nil || more || len(got) != 3 || got[0].Number != 1 || got[1].State != "CLOSED" || got[2].State != "OPEN" {
		t.Fatalf("%+v more=%v err=%v", got, more, err)
	}
}

func TestPRsByHeadStopsWhenAPageIsStillUnread(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.PRPage = 1
	for n := 1; n <= 11; n++ {
		r.PRs = append(r.PRs, githubtest.PR{Number: n, Head: "squad/acme-api-1", State: "MERGED"})
	}
	got, more, err := c.PRsByHead(ctx, "acme/api", "squad/acme-api-1")
	if err != nil || !more || len(got) != 10 {
		t.Fatalf("%d more=%v err=%v", len(got), more, err)
	}
}

func TestOpenPRs(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.PRs = []githubtest.PR{{Number: 5, Title: "Fix <b>x</b>", Author: "dev1"}, {Number: 4, Title: "draft", Author: "dev2", Draft: true}}
	prs, more, err := c.OpenPRs(ctx, "acme/api")
	if err != nil || more || len(prs) != 2 || prs[0].Number != 5 || prs[0].Author != "dev1" || !prs[1].Draft {
		t.Fatalf("%+v %v %v", prs, more, err)
	}
	if prs[0].Title != "Fix <b>x</b>" {
		t.Fatal("titles must come back verbatim (escaping is the renderer's job)")
	}
	if _, _, err := c.OpenPRs(ctx, "acme/missing"); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, _, err := c.OpenPRs(ctx, "badname"); err == nil {
		t.Fatal("bad name")
	}
}

func TestPRDetail(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.PRs = []githubtest.PR{{
		Number: 7, Author: "dev1", HeadSHA: "abc", Rollup: "SUCCESS",
		Comments: []githubtest.Comment{
			{Author: "squad-bot", Body: "<!-- squad:v1 agent=implementation kind=push round=1 -->", At: "2026-12-06T10:00:00Z"},
			{Author: "alice", Association: "OWNER", Body: "last one", At: "2026-12-06T12:00:00Z"},
			{Author: "mallory", Association: "NONE", Body: "a stranger", At: "2026-12-06T12:30:00Z"},
		},
		Reviews: []githubtest.Comment{
			{Author: "bob", Association: "MEMBER", Body: "needs work", At: "2026-12-06T11:00:00Z"},
			{Author: "carol", Association: "MEMBER", Body: "  ", At: "2026-12-06T11:30:00Z"}, // an empty approval carries nothing
		},
		Threads: [][]githubtest.Comment{{
			{Author: "bob", Association: "MEMBER", Body: "inline", At: "2026-12-06T10:30:00Z"},
			{Author: "", Body: "from a deleted account", At: "2026-12-06T10:45:00Z"}, // no association: not authorised
		}},
	}, {Number: 8, Draft: true, Closed: true, Rollup: "FAILURE"},
		{Number: 9, Rollup: "PENDING"}, {Number: 10, Rollup: "ERROR"}, {Number: 11}}

	d, err := c.PRDetail(ctx, "acme/api", 7, "squad-bot")
	if err != nil || !d.Open || d.Draft || d.HeadSHA != "abc" || d.Checks != github.ChecksPassed {
		t.Fatalf("%+v %v", d, err)
	}
	var got []string
	for _, cm := range d.Comments {
		got = append(got, cm.Author+":"+cm.Body)
	}
	want := []string{"squad-bot:<!-- squad:v1 agent=implementation kind=push round=1 -->", "bob:inline", "bob:needs work", "alice:last one"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("comments (oldest first, merged from all three sources):\n got %q\nwant %q", got, want)
	}

	for n, want := range map[int]github.Checks{8: github.ChecksFailed, 9: github.ChecksPending, 10: github.ChecksFailed, 11: github.ChecksNone} {
		d, err := c.PRDetail(ctx, "acme/api", n, "squad-bot")
		if err != nil || d.Checks != want {
			t.Errorf("PR %d: %+v %v, want checks %q", n, d, err, want)
		}
	}
	if d, _ := c.PRDetail(ctx, "acme/api", 8, "squad-bot"); d.Open || !d.Draft {
		t.Errorf("PR 8 should be a closed draft: %+v", d)
	}
	if _, err := c.PRDetail(ctx, "acme/api", 99, "squad-bot"); !errors.Is(err, github.ErrNotFound) {
		t.Errorf("missing PR: %v", err)
	}
	if _, err := c.PRDetail(ctx, "acme/missing", 1, "squad-bot"); !errors.Is(err, github.ErrNotFound) {
		t.Errorf("missing repo: %v", err)
	}
	if _, err := c.PRDetail(ctx, "badname", 1, "squad-bot"); err == nil {
		t.Error("bad name")
	}
}

func TestCreatePRAndComment(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})

	pr, err := c.CreatePR(ctx, "acme/api", github.NewPR{Title: "Add x", Body: "why", Head: "squad/x", Base: "main"})
	if err != nil || pr.Number != 1 || !strings.HasSuffix(pr.URL, "/pull/1") {
		t.Fatalf("%+v %v", pr, err)
	}
	if got := r.PRs[0]; got.Head != "squad/x" || got.Base != "main" || got.Author != "squad-bot" {
		t.Fatalf("%+v", got)
	}
	// A second PR for the same branch is refused by GitHub; surface it.
	if _, err := c.CreatePR(ctx, "acme/api", github.NewPR{Title: "again", Head: "squad/x", Base: "main"}); err == nil {
		t.Fatal("duplicate PR accepted")
	}
	if _, err := c.CreatePR(ctx, "acme/api", github.NewPR{Title: "", Head: "h", Base: "main"}); err == nil {
		t.Fatal("empty title accepted")
	}
	if _, err := c.CreatePR(ctx, "bad", github.NewPR{Title: "t", Head: "h", Base: "main"}); err == nil {
		t.Fatal("bad repo accepted")
	}

	if err := c.Comment(ctx, "acme/api", 1, "hello"); err != nil {
		t.Fatal(err)
	}
	if got := r.PRs[0].Comments; len(got) != 1 || got[0].Body != "hello" || got[0].Author != "squad-bot" {
		t.Fatalf("%+v", got)
	}
	if err := c.Comment(ctx, "acme/api", 99, "x"); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("unknown PR: %v", err)
	}
	if err := c.Comment(ctx, "acme/api", 1, "  "); err == nil {
		t.Fatal("blank comment accepted")
	}
	big := strings.Repeat("é", github.MaxCommentLen) // two bytes each
	if err := c.Comment(ctx, "acme/api", 1, big); err != nil {
		t.Fatal(err)
	}
	last := r.PRs[0].Comments[1].Body
	if len(last) > github.MaxCommentLen+20 || !utf8.ValidString(last) || !strings.HasSuffix(last, "[truncated]") {
		t.Fatalf("clip: len %d valid=%v", len(last), utf8.ValidString(last))
	}
}

func TestIssueAndPRBody(t *testing.T) {
	f, c := setup(t)
	r := f.AddRepo("acme/api", githubtest.Protection{Mode: "none"})
	r.Issues = []githubtest.Issue{{Number: 5, Title: "T", Body: strings.Repeat("é", 30000)}, {Number: 6, Title: "done", Closed: true}}
	is, err := c.Issue(ctx, "acme/api", 5)
	if err != nil || !is.Open || is.Title != "T" || !strings.HasSuffix(is.Body, "[truncated]") || !utf8.ValidString(is.Body) || len(is.Body) > 20100 {
		t.Fatalf("%v len=%d", err, len(is.Body))
	}
	if is, _ := c.Issue(ctx, "acme/api", 6); is.Open {
		t.Fatal("closed issue reported open")
	}
	if _, err := c.Issue(ctx, "acme/api", 7); !errors.Is(err, github.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	r.PRs = []githubtest.PR{{Number: 1, Body: "Implements acme/api#5.", Head: "squad/x", Base: "develop", Author: "squad-bot"}}
	d, err := c.PRDetail(ctx, "acme/api", 1, "squad-bot")
	if err != nil || d.Body != "Implements acme/api#5." {
		t.Fatalf("%+v %v", d, err)
	}
	prs, _, _ := c.OpenPRs(ctx, "acme/api")
	if len(prs) != 1 || prs[0].HeadRef != "squad/x" || prs[0].BaseRef != "develop" {
		t.Fatalf("%+v", prs)
	}
}
