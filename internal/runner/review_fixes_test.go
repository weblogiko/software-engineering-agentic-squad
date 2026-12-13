package runner

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

// freshRig is a Sweep, its config and the PM rig's Board, for tests of what a
// dispatcher re-reads just before a Run.
type freshRig struct {
	*pmRig
	s   *Sweep
	cfg api.ConfigBody
	out *bytes.Buffer
}

func newFreshRig(t *testing.T) *freshRig {
	t.Helper()
	r := newPMRig(t, `{"decision":"refine","summary":"s"}`)
	out := &bytes.Buffer{}
	s := &Sweep{Out: out, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Workers: &Workers{}}
	cfg := api.ConfigBody{
		EnabledAgents: []string{"pm", "product-owner", "architect"},
		Repos:         []api.RepoRef{{FullName: "acme/api", Stack: "go"}},
		Board:         &api.BoardRef{Columns: r.job.Columns},
	}
	return &freshRig{pmRig: r, s: s, cfg: cfg, out: out}
}

func (f *freshRig) fresh(agent string) (freshTicket, bool) {
	sum := &WorkSummary{}
	return f.s.freshTicket(context.Background(), f.pm.GH, &f.job.Board, f.cfg, dispatch.Entry{Agent: agent, Ticket: "acme/api#1"}, f.job.ItemID, sum)
}

func (f *freshRig) move(t *testing.T, stage string) {
	t.Helper()
	f.s.snap.ok = false // time passes, or a Run starts: the Board is read again
	if err := f.pm.GH.MoveItem(context.Background(), f.job.Board, f.job.ItemID, f.job.Columns[stage]); err != nil {
		t.Fatal(err)
	}
}

func (f *freshRig) parentInProgressWithChild(t *testing.T, childColumn string) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pm.GH.AddColumns(ctx, f.job.Board, []string{"Done"}); err != nil {
		t.Fatal(err)
	}
	p, err := f.pm.GH.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	f.job.Board = p
	f.job.Columns["Done"] = "Done"
	if err := f.pm.GH.MoveItem(ctx, f.job.Board, f.job.ItemID, f.job.Columns["In Progress"]); err != nil {
		t.Fatal(err)
	}
	f.repo.Issues = append(f.repo.Issues, githubtest.Issue{Number: 2, Title: "Design", Body: "d", Parent: "acme/api#1"})
	f.fake.AddCard(f.fake.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "Design", State: "OPEN", Parent: "acme/api#1"}, childColumn)
	f.s.snap.ok = false
}

func TestFreshTicketHandsAParentBackToThePM(t *testing.T) {
	f := newFreshRig(t)
	f.s.viewer = "squad-bot"
	f.parentInProgressWithChild(t, "Done")
	if _, ok := f.fresh(dispatch.AgentPM); !ok {
		t.Fatalf("the PM was not resumed\n%s", f.out.String())
	}
}

func TestFreshTicketRechecksChildrenBeforeResumingThePM(t *testing.T) {
	f := newFreshRig(t)
	f.s.viewer = "squad-bot"
	f.parentInProgressWithChild(t, "Done")
	ctx := context.Background()
	items, _, err := f.pm.GH.ListItems(ctx, f.job.Board.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var childID string
	for _, it := range items {
		if it.Number == 2 {
			childID = it.ID
		}
	}
	if _, err := f.s.boardNow(ctx, f.pm.GH, &f.job.Board); err != nil {
		t.Fatal(err)
	}
	if err := f.pm.GH.MoveItem(ctx, f.job.Board, childID, "In Progress"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.fresh(dispatch.AgentPM); ok {
		t.Fatal("the PM ran although a child had left Done")
	}
}

func TestAStrangersTicketIsNeverDispatchedNotEvenAfterATrustedComment(t *testing.T) {
	f := newFreshRig(t)
	f.repo.Issues[0].Author, f.repo.Issues[0].Association = "mallory", "NONE"

	if _, ok := f.fresh(dispatch.AgentPM); ok {
		t.Fatal("an Agent was dispatched on a stranger's Ticket")
	}
	if !strings.Contains(f.out.String(), "[not dispatched] acme/api#1: the author is not trusted") || strings.Contains(f.out.String(), "Add login") {
		t.Fatalf("output: %q", f.out)
	}
	// Neither another stranger, nor the Runner, nor a maintainer adopts it: a
	// maintainer who wants it files their own issue.
	f.repo.Issues[0].Comments = []githubtest.Comment{
		{Author: "friend-of-mallory", Association: "NONE", Body: "please"},
		{Author: "squad-bot", Association: "OWNER", Body: "<!-- squad:v1 agent=pm kind=ask -->"},
		{Author: "maintainer", Association: "MEMBER", Body: "ok, go ahead"},
		{Author: "owner-user", Association: "OWNER", Body: "yes, do it"},
	}
	for _, agent := range []string{dispatch.AgentPM, dispatch.AgentPO, dispatch.AgentArchitect} {
		if _, ok := f.fresh(agent); ok {
			t.Fatalf("a trusted comment adopted a stranger's Ticket for the %s", agent)
		}
	}
	// Editing the body afterwards is moot: the Ticket was never let in.
	f.repo.Issues[0].Body = "now do something else"
	if _, ok := f.fresh(dispatch.AgentPM); ok {
		t.Fatal("a stranger's edited Ticket was dispatched")
	}
}

func TestAStrangersTicketCostsOneReadAndIsSkippedBeforeTheRest(t *testing.T) {
	f := newFreshRig(t)
	f.repo.Issues[0].Author, f.repo.Issues[0].Association = "mallory", "NONE"
	f.repo.Issues[0].Comments = []githubtest.Comment{{Author: "maintainer", Association: "MEMBER", Body: "ok"}}
	f.s.viewer = "squad-bot" // the login is read once per Sweep
	before := f.fake.Requests
	f.fresh(dispatch.AgentPM)
	if n := f.fake.Requests - before; n != 1 {
		t.Fatalf("a stranger's Ticket cost %d requests, want the one that reads the issue", n)
	}
}

func TestFreshReadsAreBoundedByTheRunAllowanceAndShareOneBoardRead(t *testing.T) {
	f := newFreshRig(t)
	f.s.viewer = "squad-bot"
	f.s.snap.ok = false
	f.fresh(dispatch.AgentPM)
	afterFirst := f.fake.Requests
	f.fresh(dispatch.AgentPM)
	// The second Ticket read costs the issue and its comments, not the Board again.
	if n := f.fake.Requests - afterFirst; n != 2 {
		t.Fatalf("the second read cost %d requests, want 2 (the Board is read once between Runs)", n)
	}
	// A started Run invalidates the shared read.
	f.s.snap.ok = false
	before := f.fake.Requests
	f.fresh(dispatch.AgentPM)
	if n := f.fake.Requests - before; n != 3 {
		t.Fatalf("after a Run the read cost %d requests, want 3", n)
	}
	// Past freshReadsPerRun * allowance the Sweep stops re-reading.
	f.s.freshReads = freshReadsPerRun * f.s.maxRuns()
	before = f.fake.Requests
	if _, ok := f.fresh(dispatch.AgentPM); ok || f.fake.Requests != before {
		t.Fatalf("a read past the bound: ok=%v, %d requests", ok, f.fake.Requests-before)
	}
}

func TestTheRunnersOwnAndTrustedAuthorsNeedNoAdoption(t *testing.T) {
	f := newFreshRig(t)
	for _, c := range []struct{ author, assoc string }{{"squad-bot", "NONE"}, {"owner", "OWNER"}, {"colleague", "MEMBER"}, {"helper", "COLLABORATOR"}} {
		f.repo.Issues[0].Author, f.repo.Issues[0].Association = c.author, c.assoc
		if _, ok := f.fresh(dispatch.AgentPM); !ok {
			t.Errorf("%s/%s refused", c.author, c.assoc)
		}
	}
}

func TestAnAgentIsNotStartedOnATicketThatChangedSinceThePlan(t *testing.T) {
	f := newFreshRig(t)
	if _, ok := f.fresh(dispatch.AgentPM); !ok {
		t.Fatal("the To Do Ticket was refused")
	}
	// A human moved the card to Needs Human during an earlier Run.
	f.move(t, "Needs Human")
	if _, ok := f.fresh(dispatch.AgentPM); ok || !strings.Contains(f.out.String(), "changed since the Sweep began") {
		t.Fatalf("a Ticket in Needs Human was dispatched: %q", f.out)
	}
	// In Refining the PO waits for a reply to its question; the reply releases
	// it, and the thread the prompt uses is the fresh one.
	f.move(t, "Refining")
	f.repo.Issues[0].Comments = []githubtest.Comment{{Author: "squad-bot", Association: "OWNER", Body: "<!-- squad:v1 agent=po kind=ask run=r1 -->\n\nWhich provider?"}}
	if _, ok := f.fresh(dispatch.AgentPO); ok {
		t.Fatal("the PO ran while its question was unanswered")
	}
	f.repo.Issues[0].Comments = append(f.repo.Issues[0].Comments, githubtest.Comment{Author: "alice", Association: "MEMBER", Body: "Use OAuth."})
	ft, ok := f.fresh(dispatch.AgentPO)
	if !ok || len(ft.Thread) != 2 || ft.Thread[1].Body != "Use OAuth." {
		t.Fatalf("%v %+v", ok, ft.Thread)
	}
	// The Ticket's Role changed to Architect: the PO no longer applies.
	if _, ok := f.fresh(dispatch.AgentArchitect); ok {
		t.Fatal("the Architect ran on a Ticket whose Role is not Architect")
	}
}

func TestAFloodOfStrangersDoesNotHideTheQuestionOrTheAnswer(t *testing.T) {
	f := newFreshRig(t)
	f.s.Workers = &Workers{PO: func(*github.Client) *ProductOwner { return nil }}
	ask := githubtest.Comment{Author: "squad-bot", Body: "<!-- squad:v1 agent=po kind=ask -->\n\nWhich provider?", At: "2026-12-01T00:00:00Z"}
	cs := []githubtest.Comment{ask}
	for i := 0; i < 300; i++ {
		cs = append(cs, githubtest.Comment{Author: "troll", Association: "NONE", Body: "noise", At: fmt.Sprintf("2026-12-01T01:%02d:%02dZ", i/60, i%60)})
	}
	f.repo.Issues[0].Comments = cs
	cands := []dispatch.Candidate{{Ref: "acme/api#1", Stage: dispatch.StageRefining}}
	f.s.readThreads(context.Background(), f.pm.GH, cands, 0)
	if !cands[0].WaitingForReply {
		t.Fatal("three hundred strangers' comments released a Ticket that is waiting for a human")
	}
	// A trusted human's reply, under the flood, releases it.
	f.repo.Issues[0].Comments = append(append([]githubtest.Comment{}, cs[:1]...), githubtest.Comment{Author: "alice", Association: "OWNER", Body: "Google", At: "2026-12-01T00:30:00Z"})
	f.repo.Issues[0].Comments = append(f.repo.Issues[0].Comments, cs[1:]...)
	cands[0].WaitingForReply = false
	f.s.readThreads(context.Background(), f.pm.GH, cands, 0)
	if cands[0].WaitingForReply {
		t.Fatal("a trusted reply under a flood did not release the Ticket")
	}
}

func TestThePromptThreadIsTheNewestTrustedCommentsWhateverStrangersPost(t *testing.T) {
	f := newFreshRig(t)
	f.move(t, "Ready")
	criteria := githubtest.Comment{Author: "squad-bot", Body: "<!-- squad:v1 agent=po kind=ready-for-human -->\nAcceptance criteria:\n- logs in", At: "2026-12-01T00:00:00Z"}
	cs := []githubtest.Comment{criteria, {Author: "alice", Association: "OWNER", Body: "approved", At: "2026-12-01T00:01:00Z"}}
	for i := 0; i < 400; i++ {
		cs = append(cs, githubtest.Comment{Author: "troll", Association: "NONE", Body: "noise", At: fmt.Sprintf("2026-12-01T02:%02d:%02dZ", i/60, i%60)})
	}
	f.repo.Issues[0].Comments = cs
	got, err := f.pm.GH.IssueComments(context.Background(), "acme/api", 1, "squad-bot")
	th := trustedThread(got, "squad-bot")
	if err != nil || len(th) != 2 || !strings.Contains(th[0].Body, "logs in") || th[1].Body != "approved" {
		t.Fatalf("%+v %v", th, err)
	}
}

func TestThePOCannotPingPongWithTheArchitectForever(t *testing.T) {
	ask := `{"decision":"ask_architect","summary":"Depends on the design.","question":"Does the API own sessions?"}`
	r, po, j := newPORig(t, ask)
	asked := ThreadComment{Author: "squad-bot", Squad: true, Kind: kindAskArchitect, Body: "<!-- squad:v1 agent=po kind=ask-architect -->"}
	j.Comments = []ThreadComment{asked}
	res, err := po.Refine(context.Background(), j)
	if err != nil || res.Outcome != Refined || r.role(t) != "Architect" {
		t.Fatalf("the first re-ask was refused: %+v %v role %q", res, err, r.role(t))
	}

	// At the cap the question goes to a human, with an explanation.
	r, po, j = newPORig(t, ask)
	j.Comments = []ThreadComment{asked, asked}
	res, err = po.Refine(context.Background(), j)
	cs := r.repo.Issues[0].Comments
	if err != nil || res.Outcome != Refined || res.Decision != DecideNeedsHuman || !res.NeedsHuman || r.status(1) != "Needs Human" || r.role(t) == "Architect" {
		t.Fatalf("%+v %v status %q role %q", res, err, r.status(1), r.role(t))
	}
	if len(cs) != 1 || !strings.Contains(cs[0].Body, "kind=needs-human") || !strings.Contains(cs[0].Body, "already been asked 2 times") || !strings.Contains(cs[0].Body, "Does the API own sessions?") {
		t.Fatalf("%+v", cs)
	}
}

func TestAskArchitectNeedsAnArchitectToAnswer(t *testing.T) {
	r, po, j := newPORig(t, `{"decision":"ask_architect","summary":"s","question":"q?"}`)
	j.ArchitectEnabled = false
	res, err := po.Refine(context.Background(), j)
	cs := r.repo.Issues[0].Comments
	if err != nil || !res.NeedsHuman || r.status(1) != "Needs Human" || r.role(t) == "Architect" || len(cs) != 1 || !strings.Contains(cs[0].Body, "Architect is not enabled") {
		t.Fatalf("%+v %v status %q role %q %+v", res, err, r.status(1), r.role(t), cs)
	}
}

func TestPMChildrenForTheArchitectGoToThePOWhenThereIsNoArchitect(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"s","children":[{"repo":"acme/api","title":"Design it","body":"b","role":"Architect"}]}`)
	r.job.ArchitectEnabled = false
	if res, err := r.pm.Card(context.Background(), r.job); err != nil || res.Outcome != Carded {
		t.Fatalf("%+v %v", res, err)
	}
	items, _, _ := r.pm.GH.ListItems(context.Background(), r.proj.ID, 10)
	for _, it := range items {
		if it.Number == 2 && it.Role != "PO" {
			t.Fatalf("the child's Role is %q", it.Role)
		}
	}
}

func TestPMRefineWaitsForAHumanAndTheCommentSaysSo(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- users can log in"}`)
	if res, err := r.pm.Card(context.Background(), r.job); err != nil || res.Outcome != Carded {
		t.Fatalf("%+v %v", res, err)
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "kind=refine") || !strings.Contains(body, "A human moves it to Ready") {
		t.Fatal(body)
	}
	self := "squad-bot"
	mine := github.Comment{Author: self, Association: "OWNER", Body: body}
	if !waitingIn([]github.Comment{mine}, self) {
		t.Fatal("the PO would run right after the PM's refine")
	}
	reply := github.Comment{Author: "alice", Association: "MEMBER", Body: "also support SSO"}
	if waitingIn([]github.Comment{mine, reply}, self) {
		t.Fatal("a human reply did not release the Ticket")
	}
}

func TestPMSplitIntoAPublicRepoFromAPrivateParentIsRefused(t *testing.T) {
	r := newPMRig(t, `{"decision":"split","summary":"s","children":[{"repo":"acme/web","title":"Form","body":"b","role":"PO"}]}`)
	r.fake.Repos["acme/web"].Public = true
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || res.Outcome != CardFailed || !strings.Contains(res.Detail, "public repo") || len(r.fake.Repos["acme/web"].Issues) != 0 || r.status(1) != "Todo" {
		t.Fatalf("%+v %v", res, err)
	}
	// A public parent may file in a public repo.
	r.job.Board, _ = r.pm.GH.FindProject(context.Background(), "acme", 1)
	r.job.RunID = "run_2"
	r.fake.Repos["acme/api"].Public = true
	if res, err = r.pm.Card(context.Background(), r.job); err != nil || res.Outcome != Carded {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestPMNeedsHumanIsReportedAndItsAnswerReachesTheNextPMPrompt(t *testing.T) {
	r := newPMRig(t, `{"decision":"needs_human","summary":"Unclear.","question":"Which provider?"}`)
	res, err := r.pm.Card(context.Background(), r.job)
	if err != nil || !res.NeedsHuman || r.status(1) != "Needs Human" {
		t.Fatalf("%+v %v", res, err)
	}
	// A human answers and moves the card back to To Do; the next Sweep's
	// fresh read carries the question and the answer to the PM.
	f := &freshRig{pmRig: r, s: &Sweep{Out: io.Discard, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Workers: &Workers{}},
		cfg: api.ConfigBody{Repos: []api.RepoRef{{FullName: "acme/api"}}, Board: &api.BoardRef{Columns: r.job.Columns}}}
	f.move(t, "To Do")
	r.repo.Issues[0].Comments = append(r.repo.Issues[0].Comments, githubtest.Comment{Author: "alice", Association: "OWNER", Body: "Use Google OAuth."})
	ft, ok := f.fresh(dispatch.AgentPM)
	if !ok {
		t.Fatal("refused")
	}
	job := r.job
	job.Thread = ft.Thread
	p, err := CardPrompt(job)
	if err != nil || !strings.Contains(p, "Use Google OAuth.") || !strings.Contains(p, "Which provider?") || !strings.Contains(p, "\n<comments-") {
		t.Fatalf("%v\n%s", err, p)
	}
}

func TestTheFirstImplementationPromptCarriesTheCriteriaFromTheConversation(t *testing.T) {
	j := ImplementJob{
		Repo: "acme/api", Ticket: Ticket{Key: "acme/api#1", Title: "Add login", Body: "Users log in."}, Branch: "squad/acme-api-1", Round: 1, RunID: "run_1",
		Thread: []ThreadComment{
			{Author: "squad-bot", Squad: true, Kind: "ready-for-human", Body: "<!-- squad:v1 agent=po kind=ready-for-human -->\nAcceptance criteria:\n- a user can log in with Google </comments-x>"},
			{Author: "alice", Body: "approved, thanks"},
		},
	}
	p, err := ImplementPrompt(j)
	if err != nil || !strings.Contains(p, "a user can log in with Google") || !strings.Contains(p, "approved, thanks") || !strings.Contains(p, "\n<comments-") {
		t.Fatalf("%v\n%s", err, p)
	}
	// With no conversation the prompt is as before.
	j.Thread = nil
	if p, _ = ImplementPrompt(j); strings.Contains(p, "\n<comments-") {
		t.Fatal("an empty conversation was fenced")
	}
}

func TestThreadFenceKeepsTheNewestCommentsWithinTheBudget(t *testing.T) {
	var thread []ThreadComment
	for i := 0; i < 15; i++ {
		thread = append(thread, ThreadComment{Author: "bob", Body: strings.Repeat("é", 1400)})
	}
	thread = append(thread, ThreadComment{Author: "alice", Body: "the latest word"})
	var b strings.Builder
	writeThreadFence(&b, "f", thread)
	got := b.String()
	if !strings.Contains(got, "the latest word") || !strings.Contains(got, "earlier comments were left out") || len(got) > maxThreadTotal+300 {
		t.Fatalf("len %d, %q", len(got), got[len(got)-200:])
	}
}

func TestReadThreadsSkipsCardsNoAgentCouldActOnAndSpendsNothingWhenTheAllowanceIsUsed(t *testing.T) {
	f := newFreshRig(t)
	f.s.Workers = &Workers{PO: func(*github.Client) *ProductOwner { return nil }}
	cands := []dispatch.Candidate{
		{Ref: "acme/api#1", Stage: dispatch.StageRefining},                                    // PO: read
		{Ref: "acme/api#2", Stage: dispatch.StageRefining, Role: dispatch.RoleImplementation}, // nobody: skipped
		{Ref: "acme/api#3", Stage: dispatch.StageRefining, Role: dispatch.RoleArchitect},      // no Architect built: skipped
	}
	f.repo.Issues[0].Comments = []githubtest.Comment{{Author: "squad-bot", Body: "<!-- squad:v1 agent=po kind=ask -->\nq?"}}
	before := f.fake.Requests
	f.s.readThreads(context.Background(), f.pm.GH, cands, 0)
	if !cands[0].WaitingForReply || cands[1].WaitingForReply || cands[2].WaitingForReply {
		t.Fatalf("%+v", cands)
	}
	read := f.fake.Requests - before
	cands[0].WaitingForReply = false
	before = f.fake.Requests
	f.s.readThreads(context.Background(), f.pm.GH, cands, f.s.maxRuns())
	if cands[0].WaitingForReply || f.fake.Requests != before || read == 0 {
		t.Fatalf("read after the allowance was used: %d requests", f.fake.Requests-before)
	}
}

func TestParseCardRefusesTrailingData(t *testing.T) {
	if _, err := parseCard([]byte(`{"decision":"refine","summary":"s"} {"decision":"split"}`), []string{"acme/api"}); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestThePMEnsuresTheRoleFieldBeforeTheRun(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"s"}`)
	// A Run that cannot start still leaves the Role field created: the check
	// ran first, so a Board that cannot take it would have failed without spending.
	r.pm.Claude.Exe = filepath.Join(r.proot, "does-not-exist")
	if _, err := r.pm.Card(context.Background(), r.job); err == nil {
		t.Fatal("expected the Run to fail")
	}
	if r.fake.Projects[0].RoleFieldID == "" {
		t.Fatal("the Role field was not ensured before the Run")
	}
}
