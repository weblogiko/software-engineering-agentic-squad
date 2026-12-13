package dispatch

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func world() World {
	return World{
		Enabled:     []string{AgentPM, AgentPO, AgentArchitect, "implementation-go"},
		ActiveRepos: []string{"acme/api"},
		Candidates: []Candidate{
			{Ref: "acme/api#1", Stage: StageToDo, Stack: "go"},
			{Ref: "acme/api#2", Stage: StageRefining, Role: RolePO, Stack: "go"},
			{Ref: "acme/api#3", Stage: StageRefining, Role: RoleArchitect, Stack: "go"},
			{Ref: "acme/api#4", Stage: StageReady, Stack: "go"},
			{Ref: "acme/api#5", Stage: StageReady, Stack: "go", NeedsHuman: true},
			{Ref: "acme/api#6", Stage: StageReady, Stack: "go", Busy: true},
			{Ref: "acme/api#7", Stage: StageReady, Stack: "go", Blockers: []string{"acme/api#4"}},
			{Ref: "other/repo#1", Stage: StageToDo, Stack: "go"},
			{Ref: "acme/api#8", Stage: StageReady, Stack: "python"},
			{Ref: "acme/api#9", Stage: StageInProgress, Stack: "go"},
		},
	}
}

func e(agent, ticket string, after ...string) Entry {
	return Entry{Agent: agent, Ticket: ticket, Reason: "because", After: after}
}

func TestAllowedFollowsStageAndRole(t *testing.T) {
	for name, c := range map[string]struct {
		c    Candidate
		want []string
	}{
		"to do goes to the PM":            {Candidate{Stage: StageToDo}, []string{AgentPM}},
		"refining goes to the PO":         {Candidate{Stage: StageRefining}, []string{AgentPO}},
		"refining with Architect role":    {Candidate{Stage: StageRefining, Role: RoleArchitect}, []string{AgentArchitect}},
		"ready goes to the stack's Agent": {Candidate{Stage: StageReady, Stack: "go"}, []string{"implementation-go"}},
		"ready with a PO role waits":      {Candidate{Stage: StageReady, Stack: "go", Role: RolePO}, nil},
		"ready with no stack":             {Candidate{Stage: StageReady}, nil},
		"planned is not started":          {Candidate{Stage: StagePlanned, Stack: "go"}, nil},
		"in progress is left alone":       {Candidate{Stage: StageInProgress, Stack: "go"}, nil},
		"in progress returns to the PM":   {Candidate{Stage: StageInProgress, ResumePM: true}, []string{AgentPM}},
		"planned returns to the PM":       {Candidate{Stage: StagePlanned, ResumePM: true}, []string{AgentPM}},
		"an ignored column":               {Candidate{Stage: ""}, nil},
		"needs human is ignored":          {Candidate{Stage: StageToDo, NeedsHuman: true}, nil},
	} {
		if got := c.c.Allowed(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestValidateAcceptsAWellFormedPlan(t *testing.T) {
	p := Plan{Entries: []Entry{e(AgentPM, "acme/api#1"), e(AgentPO, "acme/api#2"), e(AgentArchitect, "acme/api#3"), e("implementation-go", "acme/api#4")}}
	acc, rej := Validate(p, world())
	if len(acc) != 4 || len(rej) != 0 {
		t.Fatalf("%+v %+v", acc, rej)
	}
}

func TestValidateRejectsWhatTheRulesForbid(t *testing.T) {
	w := world()
	for name, c := range map[string]struct {
		e    Entry
		want string
	}{
		"unknown ticket":        {e(AgentPM, "acme/api#99"), "not on the Board"},
		"malformed ref":         {e(AgentPM, "acme/api"), "not on the Board"},
		"inactive repo":         {e(AgentPM, "other/repo#1"), "repo is not active"},
		"needs human":           {e("implementation-go", "acme/api#5"), "needs a human"},
		"busy":                  {e("implementation-go", "acme/api#6"), "already in progress"},
		"agent not enabled":     {e("implementation-python", "acme/api#8"), "not enabled"},
		"wrong agent for stage": {e("implementation-go", "acme/api#1"), "may not act"},
		"in progress":           {e(AgentPO, "acme/api#9"), "may not act"},
		"no reason":             {Entry{Agent: AgentPM, Ticket: "acme/api#1"}, "reason"},
		"long reason":           {Entry{Agent: AgentPM, Ticket: "acme/api#1", Reason: strings.Repeat("x", MaxReason+1)}, "reason"},
	} {
		acc, rej := Validate(Plan{Entries: []Entry{c.e}}, w)
		if len(acc) != 0 || len(rej) != 1 || !strings.Contains(rej[0].Reason, c.want) {
			t.Errorf("%s: %+v %+v", name, acc, rej)
		}
	}
	// An Agent that is not enabled is refused even if the Ticket would allow it.
	w.Enabled = nil
	if acc, _ := Validate(Plan{Entries: []Entry{e(AgentPM, "acme/api#1")}}, w); len(acc) != 0 {
		t.Fatal("ran an Agent the Hub has not enabled")
	}
}

func TestValidateRejectsDuplicates(t *testing.T) {
	acc, rej := Validate(Plan{Entries: []Entry{e(AgentPM, "acme/api#1"), e(AgentPM, "acme/api#1")}}, world())
	if len(acc) != 1 || len(rej) != 1 || !strings.Contains(rej[0].Reason, "more than once") {
		t.Fatalf("%+v %+v", acc, rej)
	}
}

func TestBlockedTicketsNeedTheirBlockerPlannedFirst(t *testing.T) {
	w := world()
	// 7 is blocked by 4. Alone, it is refused.
	if acc, rej := Validate(Plan{Entries: []Entry{e("implementation-go", "acme/api#7")}}, w); len(acc) != 0 || len(rej) != 1 {
		t.Fatalf("%+v %+v", acc, rej)
	}
	// With 4 planned and named in "after", both run, 4 first, whatever the PM's order.
	acc, rej := Validate(Plan{Entries: []Entry{e("implementation-go", "acme/api#7", "acme/api#4"), e("implementation-go", "acme/api#4")}}, w)
	if len(rej) != 0 || len(acc) != 2 || acc[0].Ticket != "acme/api#4" || acc[1].Ticket != "acme/api#7" {
		t.Fatalf("%+v %+v", acc, rej)
	}
	// If the blocker is rejected, what waited for it is rejected too.
	w.Candidates[3].Busy = true
	acc, rej = Validate(Plan{Entries: []Entry{e("implementation-go", "acme/api#7", "acme/api#4"), e("implementation-go", "acme/api#4")}}, w)
	if len(acc) != 0 || len(rej) != 2 {
		t.Fatalf("%+v %+v", acc, rej)
	}
}

func TestAfterLinksMustBeInThePlanAndAcyclic(t *testing.T) {
	w := world()
	if acc, _ := Validate(Plan{Entries: []Entry{e(AgentPM, "acme/api#1", "acme/api#2")}}, w); len(acc) != 0 {
		t.Fatal("waited for a Ticket that is not planned")
	}
	if acc, _ := Validate(Plan{Entries: []Entry{e(AgentPM, "acme/api#1", "acme/api#1")}}, w); len(acc) != 0 {
		t.Fatal("a Ticket waited for itself")
	}
	acc, rej := Validate(Plan{Entries: []Entry{e(AgentPM, "acme/api#1", "acme/api#2"), e(AgentPO, "acme/api#2", "acme/api#1")}}, w)
	if len(acc) != 0 || len(rej) != 2 || !strings.Contains(rej[0].Reason, "cycle") {
		t.Fatalf("%+v %+v", acc, rej)
	}
}

func TestParseIsStrict(t *testing.T) {
	good := `{"entries":[{"agent":"pm","ticket":"acme/api#1","reason":"new"}]}`
	if p, err := Parse(json.RawMessage(good)); err != nil || len(p.Entries) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	for name, raw := range map[string]string{
		"empty":         ``,
		"not json":      `nope`,
		"unknown field": `{"entries":[],"run":"rm -rf /"}`,
		"unknown entry": `{"entries":[{"agent":"pm","ticket":"a/b#1","reason":"r","cmd":"x"}]}`,
		"trailing":      `{"entries":[]} {"entries":[]}`,
		"too many":      `{"entries":[` + strings.Repeat(`{"agent":"pm","ticket":"a/b#1","reason":"r"},`, MaxEntries) + `{"agent":"pm","ticket":"a/b#1","reason":"r"}]}`,
	} {
		if _, err := Parse(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The schema handed to the CLI must itself be valid JSON.
	if !json.Valid([]byte(Schema)) {
		t.Fatal("Schema is not valid JSON")
	}
}
