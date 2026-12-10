package runner

import (
	"reflect"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
)

func TestCandidatesLeaveOutWhatTheSquadIgnores(t *testing.T) {
	cols := map[string]string{"To Do": "Todo", "Ready": "Ready", "Needs Human": "Needs Human"}
	items := []github.Item{
		{ID: "1", Type: "ISSUE", Repo: "acme/api", Number: 1, State: "OPEN", Status: "Ready", Role: "Implementation", BlockedBy: []string{"acme/api#9"}},
		{ID: "2", Type: "ISSUE", Repo: "acme/api", Number: 2, State: "OPEN", Status: "Needs Human"},
		{ID: "3", Type: "PULL_REQUEST", Repo: "acme/api", Number: 3, State: "OPEN", Status: "Ready"},
		{ID: "4", Type: "DRAFT_ISSUE", Status: "Todo"},
		{ID: "5", Type: "ISSUE", Repo: "acme/api", Number: 5, State: "CLOSED", Status: "Ready"},
		{ID: "6", Type: "ISSUE", Repo: "acme/api", Number: 6, State: "OPEN", Status: "Backlog"},
		{ID: "7", Type: "ISSUE", Repo: "acme/api", Number: 7, State: "OPEN"},
		{ID: "8", Type: "ISSUE", Repo: "other/repo", Number: 8, State: "OPEN", Status: "Ready"},
	}
	got := candidatesFrom(items, cols, map[string]string{"acme/api": "go"}, []string{"acme/api"})
	want := []dispatch.Candidate{
		{Ref: "acme/api#1", Stage: "Ready", Role: "Implementation", Stack: "go", Blockers: []string{"acme/api#9"}},
		{Ref: "acme/api#2", Stage: "Needs Human", Stack: "go", NeedsHuman: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestCandidatesMatchARepoWhateverItsLetterCase(t *testing.T) {
	cols := map[string]string{"Needs Human": "Needs Human", "To Do": "Todo"}
	items := []github.Item{
		{Type: "ISSUE", Repo: "Acme/API", Number: 1, State: "OPEN", Status: "Needs Human"},
	}
	got := candidatesFrom(items, cols, map[string]string{"acme/api": "go"}, []string{"acme/api"})
	want := []dispatch.Candidate{{Ref: "Acme/API#1", Stage: "Needs Human", Stack: "go", NeedsHuman: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestConfiguredRepoMatchesWhateverItsLetterCase(t *testing.T) {
	name, stack := configuredRepo([]api.RepoRef{{FullName: "acme/api", Stack: "go"}}, "Acme/API")
	if name != "acme/api" || stack != "go" {
		t.Fatalf("name %q stack %q", name, stack)
	}
	name, stack = configuredRepo([]api.RepoRef{{FullName: "acme/api", Stack: "go"}}, "other/repo")
	if name != "other/repo" || stack != "" {
		t.Fatalf("unknown repo: name %q stack %q", name, stack)
	}
}

func TestObviousPlanNamesOnlyTicketsWithOneAllowedAgent(t *testing.T) {
	p := obviousPlan([]dispatch.Candidate{
		{Ref: "acme/api#1", Stage: "Ready", Stack: "go"},
		{Ref: "acme/api#2", Stage: "Needs Human", Stack: "go", NeedsHuman: true},
		{Ref: "acme/api#3", Stage: "Refining", Stack: "go"},
		{Ref: "acme/api#4", Stage: "Ready"}, // no Stack
	})
	if len(p.Entries) != 2 || p.Entries[0].Agent != "implementation-go" || p.Entries[1].Agent != "product-owner" {
		t.Fatalf("%+v", p)
	}
}
