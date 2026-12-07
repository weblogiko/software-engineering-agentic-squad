package runner

import (
	"bytes"
	"context"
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
	if err := f.pm.GH.MoveItem(context.Background(), f.job.Board, f.job.ItemID, f.job.Columns[stage]); err != nil {
		t.Fatal(err)
	}
}

func TestAStrangersTicketGetsNoAgentUntilATrustedHumanComments(t *testing.T) {
	f := newFreshRig(t)
	f.repo.Issues[0].Author, f.repo.Issues[0].Association = "mallory", "NONE"

	if _, ok := f.fresh(dispatch.AgentPM); ok {
		t.Fatal("an Agent was dispatched on a stranger's Ticket")
	}
	if !strings.Contains(f.out.String(), "[not dispatched] acme/api#1: the author is not trusted") || strings.Contains(f.out.String(), "Add login") {
		t.Fatalf("output: %q", f.out)
	}
	// Another stranger's comment is not an adoption; neither is the Runner's own.
	f.repo.Issues[0].Comments = []githubtest.Comment{
		{Author: "friend-of-mallory", Association: "NONE", Body: "please"},
		{Author: "squad-bot", Association: "OWNER", Body: "<!-- squad:v1 agent=pm kind=ask -->"},
	}
	if _, ok := f.fresh(dispatch.AgentPM); ok {
		t.Fatal("a stranger's comment or the Runner's own adopted the Ticket")
	}
	// A maintainer's comment adopts it.
	f.repo.Issues[0].Comments = append(f.repo.Issues[0].Comments, githubtest.Comment{Author: "maintainer", Association: "MEMBER", Body: "ok, go ahead"})
	ft, ok := f.fresh(dispatch.AgentPM)
	if !ok || ft.Ticket.Title != "Add login" {
		t.Fatalf("adopted Ticket refused: %v", ok)
	}
	// The thread that reaches a prompt holds only trusted comments.
	for _, c := range ft.Thread {
		if c.Author == "friend-of-mallory" {
			t.Fatalf("an untrusted comment reached the thread: %+v", ft.Thread)
		}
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

func TestAFullWindowOfUntrustedCommentsDoesNotHideTheQuestion(t *testing.T) {
	ask := github.Comment{Author: "squad-bot", Body: "<!-- squad:v1 agent=po kind=ask -->\n\nWhich provider?"}
	spam := func(n int) []github.Comment {
		var cs []github.Comment
		for i := 0; i < n; i++ {
			cs = append(cs, github.Comment{Author: "troll", Association: "NONE", Body: "noise"})
		}
		return cs
	}
	// The question is visible: waiting, as before.
	if !waitingIn(append([]github.Comment{ask}, spam(5)...), "squad-bot") {
		t.Fatal("not waiting")
	}
	// Thirty untrusted comments pushed it out of view: fail closed.
	if !waitingIn(spam(threadWindow), "squad-bot") {
		t.Fatal("a full window of strangers released the Ticket")
	}
	// A short thread with nothing counted is simply not waiting.
	if waitingIn(spam(3), "squad-bot") {
		t.Fatal("a short thread of strangers holds the Ticket")
	}
	// A trusted human's reply inside a full window releases it.
	full := append(spam(threadWindow-1), github.Comment{Author: "alice", Association: "OWNER", Body: "answer"})
	if waitingIn(full, "squad-bot") {
		t.Fatal("a human reply did not release the Ticket")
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
