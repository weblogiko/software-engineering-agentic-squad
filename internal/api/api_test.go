package api

import (
	"strings"
	"testing"
)

func TestDefaultConfigIsValidAndInert(t *testing.T) {
	c := DefaultConfig()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.EnabledAgents) != 0 || c.AgentEnabled("implementation-go") {
		t.Fatal("the default config must enable no Agent")
	}
}

func TestConfigValidate(t *testing.T) {
	ok := func(mod func(*ConfigBody)) ConfigBody { c := DefaultConfig(); mod(&c); return c }
	good := []ConfigBody{
		ok(func(c *ConfigBody) {}),
		ok(func(c *ConfigBody) { c.Concurrency = 4; c.RetryLimit = 5; c.BudgetDailyUSD = 12.5 }),
		ok(func(c *ConfigBody) {
			c.EnabledAgents = []string{"implementation-go", "reviewer-go"}
			c.Repos = []RepoRef{{FullName: "acme/api", Stack: "go"}}
		}),
	}
	for i, c := range good {
		if err := c.Validate(); err != nil {
			t.Errorf("good[%d]: %v", i, err)
		}
	}
	bad := map[string]ConfigBody{
		"concurrency 0":  ok(func(c *ConfigBody) { c.Concurrency = 0 }),
		"concurrency 99": ok(func(c *ConfigBody) { c.Concurrency = 99 }),
		"retry 0":        ok(func(c *ConfigBody) { c.RetryLimit = 0 }),
		"negative money": ok(func(c *ConfigBody) { c.BudgetDailyUSD = -1 }),
		"agent name":     ok(func(c *ConfigBody) { c.EnabledAgents = []string{"Bad Agent"} }),
		"repo name":      ok(func(c *ConfigBody) { c.Repos = []RepoRef{{FullName: "noslash"}} }),
		"repo traversal": ok(func(c *ConfigBody) { c.Repos = []RepoRef{{FullName: "a/.."}} }),
		"repo twice": ok(func(c *ConfigBody) {
			c.Repos = []RepoRef{{FullName: "A/b"}, {FullName: "a/B"}}
		}),
	}
	for name, c := range bad {
		if c.Validate() == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestRequestValidation(t *testing.T) {
	run := RunStartRequest{SweepID: "sw_1", Ticket: "o/r#1", Agent: "impl-go", Platform: "claude", Repo: "o/r"}
	if err := run.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*RunStartRequest){
		"no sweep":    func(r *RunStartRequest) { r.SweepID = "" },
		"no ticket":   func(r *RunStartRequest) { r.Ticket = "" },
		"long ticket": func(r *RunStartRequest) { r.Ticket = strings.Repeat("x", 201) },
		"bad agent":   func(r *RunStartRequest) { r.Agent = "../etc" },
		"no platform": func(r *RunStartRequest) { r.Platform = "" },
		"bad repo":    func(r *RunStartRequest) { r.Repo = "x" },
	} {
		r := run
		mod(&r)
		if r.Validate() == nil {
			t.Errorf("run %s: want error", name)
		}
	}

	if (RunFinishRequest{Status: RunSucceeded}).Validate() != nil {
		t.Error("succeeded must be valid")
	}
	for _, f := range []RunFinishRequest{
		{Status: "running"}, {Status: "abandoned"}, {Status: ""},
		{Status: RunFailed, TokensIn: -1}, {Status: RunFailed, USDEstimated: -0.01},
		{Status: RunFailed, Error: strings.Repeat("x", MaxMessageLen+1)},
	} {
		if f.Validate() == nil {
			t.Errorf("finish %+v: want error", f)
		}
	}

	for _, e := range []EventRequest{{Kind: ""}, {Kind: "Bad Kind"}, {Kind: "ok", Message: strings.Repeat("x", MaxMessageLen+1)}} {
		if e.Validate() == nil {
			t.Errorf("event %+v: want error", e)
		}
	}
	if (EventRequest{Kind: "card.moved", Message: "m"}).Validate() != nil {
		t.Error("good event refused")
	}

	if (PreflightRequest{}).Validate() == nil {
		t.Error("empty checks must fail")
	}
	if (PreflightRequest{Checks: []Check{{Name: "x", Status: "maybe"}}}).Validate() == nil {
		t.Error("bad check status must fail")
	}
	if (PreflightRequest{Checks: []Check{{Name: "token", Status: CheckOK}}}).Validate() != nil {
		t.Error("good check refused")
	}
}

func TestBoardRefValidation(t *testing.T) {
	cols := map[string]string{}
	for _, s := range MandatoryStages {
		cols[s] = s
	}
	mk := func(mod func(*BoardRef)) ConfigBody {
		c := DefaultConfig()
		b := BoardRef{Kind: BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: map[string]string{}}
		for k, v := range cols {
			b.Columns[k] = v
		}
		mod(&b)
		c.Board = &b
		return c
	}
	if err := mk(func(*BoardRef) {}).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*BoardRef){
		"kind":          func(b *BoardRef) { b.Kind = "jira" },
		"owner":         func(b *BoardRef) { b.Owner = "bad owner!" },
		"project":       func(b *BoardRef) { b.Project = 0 },
		"unknown stage": func(b *BoardRef) { b.Columns["Icebox"] = "Icebox" },
		"missing stage": func(b *BoardRef) { delete(b.Columns, "Ready") },
		"empty column":  func(b *BoardRef) { b.Columns["Ready"] = "" },
	} {
		if err := mk(mod).Validate(); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
