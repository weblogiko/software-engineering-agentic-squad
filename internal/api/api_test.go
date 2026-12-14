package api

import (
	"encoding/json"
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
	// A legacy body keeps the original error text.
	if err := mk(func(b *BoardRef) { b.Kind = "jira" }).Validate(); err == nil || !strings.Contains(err.Error(), `board.kind "jira" is not supported`) {
		t.Fatalf("legacy kind error: %v", err)
	}
}

func mandatoryColumns() map[string]string {
	cols := map[string]string{}
	for _, s := range MandatoryStages {
		cols[s] = s
	}
	return cols
}

func TestSeveralBoards(t *testing.T) {
	cols := mandatoryColumns()
	entry := func(n int, repos ...string) BoardEntry {
		return BoardEntry{Kind: BoardKindGitHubProjects, Owner: "acme", Project: n, Columns: cols, Repos: repos}
	}
	base := DefaultConfig()
	base.Repos = []RepoRef{{FullName: "acme/api", Stack: "go"}, {FullName: "acme/web", Stack: "javascript"}}
	base.Boards = []BoardEntry{entry(1, "acme/api"), entry(2, "acme/api", "acme/web")}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}

	// One explicit Board is shape 2: the list is the attachment, and it must cover every monitored repo.
	one := DefaultConfig()
	one.Repos = []RepoRef{{FullName: "acme/api", Stack: "go"}}
	one.Boards = []BoardEntry{entry(1, "acme/api")}
	if err := one.Validate(); err != nil {
		t.Fatal(err)
	}
	// Empty boards beside a single board is still shape 1.
	legacy := DefaultConfig()
	legacy.Board = &BoardRef{Kind: BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: cols}
	legacy.Boards = []BoardEntry{}
	if err := legacy.Validate(); err != nil {
		t.Fatal(err)
	}

	bad := map[string]func(c *ConfigBody){
		"both": func(c *ConfigBody) {
			c.Board = &BoardRef{Kind: BoardKindGitHubProjects, Owner: "acme", Project: 9, Columns: cols}
		},
		"duplicate": func(c *ConfigBody) { c.Boards = append(c.Boards, entry(1, "acme/web")) },
		"case id": func(c *ConfigBody) {
			e := entry(1, "acme/web")
			e.Owner = "Acme"
			c.Boards = append(c.Boards, e)
		},
		"kind": func(c *ConfigBody) { c.Boards[0].Kind = "jira" },
		"repo twice": func(c *ConfigBody) {
			c.Boards[0].Repos = []string{"acme/api", "Acme/API"}
		},
		"not monitored": func(c *ConfigBody) { c.Boards[0].Repos = []string{"acme/other"} },
		"unattached":    func(c *ConfigBody) { c.Boards[1].Repos = []string{"acme/api"} },
		"subset alone": func(c *ConfigBody) {
			c.Boards = []BoardEntry{entry(1, "acme/api")}
		},
	}
	for name, mod := range bad {
		c := base
		c.Boards = append([]BoardEntry{}, base.Boards...)
		c.Repos = append([]RepoRef{}, base.Repos...)
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("%s: want error", name)
		}
	}
	both := base
	both.Board = &BoardRef{Kind: BoardKindGitHubProjects, Owner: "acme", Project: 9, Columns: cols}
	if err := both.Validate(); err == nil || !strings.Contains(err.Error(), "board and boards cannot both be set") {
		t.Fatalf("both: %v", err)
	}
}

func TestLegacyBoardReposAreRejected(t *testing.T) {
	cols := mandatoryColumns()
	raw := `{
		"concurrency": 1,
		"retry_limit": 3,
		"budget_daily_usd": 0,
		"enabled_agents": [],
		"repos": [{"full_name": "acme/api", "stack": "go"}],
		"board": {"kind": "github-projects", "owner": "acme", "project": 1, "columns": ` + mustColumns(t, cols) + `, "repos": ["acme/api"]}
	}`
	var c ConfigBody
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "board must not list repos") {
		t.Fatalf("got %v", err)
	}
	// The rejection survives a re-encode, which is what the Hub does before the Runner validates.
	again, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var c2 ConfigBody
	if err := json.Unmarshal(again, &c2); err != nil {
		t.Fatal(err)
	}
	if err := c2.Validate(); err == nil || !strings.Contains(err.Error(), "board must not list repos") {
		t.Fatalf("round trip: %v", err)
	}
	// encoding/json matches object keys without regard to case. A capitalised
	// key is the same legacy list and must not be accepted as shape 1.
	mixed := strings.Replace(raw, `"repos": ["acme/api"]`, `"Repos": ["acme/api"]`, 1)
	var c3 ConfigBody
	if err := json.Unmarshal([]byte(mixed), &c3); err != nil {
		t.Fatal(err)
	}
	if err := c3.Validate(); err == nil || !strings.Contains(err.Error(), "board must not list repos") {
		t.Fatalf("mixed case: %v", err)
	}
	// A shape 1 body without that list still validates, and its JSON has no repos on board.
	ok := DefaultConfig()
	ok.Board = &BoardRef{Kind: BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: cols}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(ok)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"repos"`) && strings.Contains(string(b), `"board"`) {
		var peek struct {
			Board map[string]json.RawMessage `json:"board"`
		}
		if json.Unmarshal(b, &peek) == nil {
			if _, has := peek.Board["repos"]; has {
				t.Fatalf("shape 1 re-encoded a repos list: %s", b)
			}
		}
	}
}

func mustColumns(t *testing.T, cols map[string]string) string {
	t.Helper()
	b, err := json.Marshal(cols)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
