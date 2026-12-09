package github_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

// boardWithRepo is a Board with the squad's columns and a repo to file issues in.
func boardWithRepo(t *testing.T) (*githubtest.Fake, *github.Client, github.Project, *githubtest.Repo) {
	t.Helper()
	f, c := setup(t)
	f.AddProject("acme", 1)
	repo := f.AddRepo("acme/api", githubtest.Protection{Mode: "classic", Conversation: true})
	p, err := c.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddColumns(ctx, p, []string{"To Do", "Refining", "Ready"}); err != nil {
		t.Fatal(err)
	}
	if p, err = c.FindProject(ctx, "acme", 1); err != nil {
		t.Fatal(err)
	}
	return f, c, p, repo
}

func TestEnsureRoleFieldCreatesItOnceAndNeverEditsAnExistingOne(t *testing.T) {
	f, c, p, _ := boardWithRepo(t)
	if p.RoleFieldID != "" {
		t.Fatal("a new Project has no Role field")
	}
	p, err := c.EnsureRoleField(ctx, p)
	if err != nil || p.RoleFieldID == "" || len(p.Roles) != len(github.Roles) {
		t.Fatalf("%+v %v", p, err)
	}
	before := f.Mutations
	p2, err := c.FindProject(ctx, "acme", 1)
	if err != nil || p2.RoleFieldID != p.RoleFieldID {
		t.Fatalf("%+v %v", p2, err)
	}
	if p2, err = c.EnsureRoleField(ctx, p2); err != nil || f.Mutations != before {
		t.Fatalf("an existing Role field was touched: %v (mutations %d -> %d)", err, before, f.Mutations)
	}
	// An existing field that lacks an option is reported, not rewritten.
	f.Lock()
	f.Projects[0].RoleOptions = f.Projects[0].RoleOptions[:1]
	f.Unlock()
	p3, _ := c.FindProject(ctx, "acme", 1)
	if _, err := c.EnsureRoleField(ctx, p3); err == nil || !strings.Contains(err.Error(), "no \"") {
		t.Fatalf("missing option not reported: %v", err)
	}
}

func TestEnsureRoleFieldReusesAFieldAnotherCallerCreated(t *testing.T) {
	f, c, p, _ := boardWithRepo(t)
	created, err := c.EnsureRoleField(ctx, p)
	if err != nil || created.RoleFieldID == "" {
		t.Fatalf("setup: %+v %v", created, err)
	}
	// This copy was read before Role existed. Creating it again must adopt
	// the field that is already there, not fail the card.
	again, err := c.EnsureRoleField(ctx, p)
	if err != nil || again.RoleFieldID != created.RoleFieldID || len(again.Roles) != len(github.Roles) {
		t.Fatalf("%+v %v", again, err)
	}
	missing := p
	missing.Owner, missing.ID = "nobody", "PVT_missing"
	if _, err := c.EnsureRoleField(ctx, missing); err == nil {
		t.Fatal("a Project that cannot take the field should still fail")
	}
	if f.Projects[0].RoleFieldID != created.RoleFieldID {
		t.Fatal("the failed call created a second Role field")
	}
}

func TestCreateIssueValidatesAndReturnsNodeID(t *testing.T) {
	_, c, _, repo := boardWithRepo(t)
	is, err := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "  Add login  ", Body: "details"})
	if err != nil || is.Number != 1 || is.NodeID == "" || is.Title != "Add login" || len(repo.Issues) != 1 {
		t.Fatalf("%+v %v", is, err)
	}
	for name, in := range map[string]github.NewIssue{
		"empty title":    {Title: "  "},
		"multi-line":     {Title: "a\nb"},
		"long title":     {Title: strings.Repeat("x", github.MaxTitleLen+1)},
		"oversized body": {Title: "t", Body: strings.Repeat("x", github.MaxBodyLen+1)},
	} {
		if _, err := c.CreateIssue(ctx, "acme/api", in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := c.CreateIssue(ctx, "not-a-repo", github.NewIssue{Title: "t"}); err == nil {
		t.Error("a bad repo name was accepted")
	}
	if got, err := c.Issue(ctx, "acme/api", 1); err != nil || got.NodeID != is.NodeID {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestChildTicketOnTheBoard(t *testing.T) {
	_, c, p, _ := boardWithRepo(t)
	p, err := c.EnsureRoleField(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	parent, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "Parent"})
	child, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "Child"})
	dep, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "Dependency"})

	pi, err := c.AddToProject(ctx, p, parent.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := c.AddToProject(ctx, p, parent.NodeID); err != nil || again != pi {
		t.Fatalf("adding twice made a second card: %q %q %v", pi, again, err)
	}
	if err := c.LinkSubIssue(ctx, parent.NodeID, child.NodeID); err != nil {
		t.Fatal(err)
	}
	if err := c.AddBlockedBy(ctx, child.NodeID, dep.NodeID); err != nil {
		t.Fatal(err)
	}
	ci, err := c.AddToProject(ctx, p, child.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.MoveItem(ctx, p, ci, "Refining"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetRole(ctx, p, ci, github.RolePO); err != nil {
		t.Fatal(err)
	}

	items, _, err := c.ListItems(ctx, p.ID, 100)
	if err != nil || len(items) != 2 {
		t.Fatalf("%+v %v", items, err)
	}
	var got github.Item
	for _, it := range items {
		if it.Number == child.Number {
			got = it
		}
	}
	if got.Status != "Refining" || got.Role != "PO" || got.Parent != "acme/api#1" || !reflect.DeepEqual(got.BlockedBy, []string{"acme/api#3"}) {
		t.Fatalf("%+v", got)
	}
}

func TestBlockerThatIsClosedNoLongerBlocks(t *testing.T) {
	f, c, p, repo := boardWithRepo(t)
	a, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "A"})
	b, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "B"})
	if err := c.AddBlockedBy(ctx, a.NodeID, b.NodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddToProject(ctx, p, a.NodeID); err != nil {
		t.Fatal(err)
	}
	f.Lock()
	repo.Issues[1].Closed = true
	f.Unlock()
	items, _, _ := c.ListItems(ctx, p.ID, 10)
	if len(items) != 1 || len(items[0].BlockedBy) != 0 {
		t.Fatalf("%+v", items)
	}
}

func TestTicketWritesRefuseBadInput(t *testing.T) {
	_, c, p, _ := boardWithRepo(t)
	a, _ := c.CreateIssue(ctx, "acme/api", github.NewIssue{Title: "A"})
	ai, _ := c.AddToProject(ctx, p, a.NodeID)
	if err := c.SetRole(ctx, p, ai, github.RolePO); err == nil {
		t.Error("set a Role before the field exists")
	}
	p, _ = c.EnsureRoleField(ctx, p)
	if err := c.SetRole(ctx, p, ai, "Wizard"); err == nil {
		t.Error("set a Role that is not one of ours")
	}
	if err := c.MoveItem(ctx, p, ai, "No Such Column"); err == nil {
		t.Error("moved a card to a column that does not exist")
	}
	if err := c.LinkSubIssue(ctx, a.NodeID, a.NodeID); err == nil {
		t.Error("an issue was made its own sub-issue")
	}
	if err := c.AddBlockedBy(ctx, a.NodeID, a.NodeID); err == nil {
		t.Error("an issue was made to block itself")
	}
	if _, err := c.AddToProject(ctx, github.Project{}, a.NodeID); err == nil {
		t.Error("added to a Project with no id")
	}
}
