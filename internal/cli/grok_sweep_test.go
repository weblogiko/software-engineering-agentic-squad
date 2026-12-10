package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
)

func TestSweepRunsThePMThroughTheAgentCommandWhenOnlyGrokIsEnabled(t *testing.T) {
	w := newWorld(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(root, "agent")
	calls := filepath.Join(root, "calls")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then printf '%s\\n' 'grok 2.0.15 (test)'; exit 0; fi\nprintf '%s\\n' \"$@\" > '" + calls + "'\n" +
		"echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"structured_output\":{\"decision\":\"refine\",\"summary\":\"clear enough\"}}'\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	host, _, err := config.Load(w.paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	host.Platforms = map[string]config.PlatformConfig{
		"grok": {Enabled: true, Path: exe},
	}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	prev := w.env.Exec
	w.env.Exec = func(ctx context.Context, path string, args []string, env []string) ([]byte, int, error) {
		if path == exe && len(args) == 1 && args[0] == "--version" {
			return []byte("grok 2.0.15 (test) [unified]\n"), 0, nil
		}
		if path == exe && strings.Join(args, " ") == "status --format json" {
			return []byte(`{"isAuthenticated":true}`), 0, nil
		}
		return prev(ctx, path, args, env)
	}
	w.env.CacheDir = filepath.Join(root, "cache")
	w.setHubConfig(func(c *api.ConfigBody) {
		c.EnabledAgents = []string{"pm"}
		c.Concurrency = 1
	})

	repo := w.gh.Repos["acme/api"]
	repo.Issues = []githubtest.Issue{{Number: 12, Title: "Add a button", Body: "A button on the home page."}}
	w.gh.AddCard(w.gh.Projects[0], githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 12, Title: "Add a button", State: "OPEN"}, "Todo")

	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "[run] pm on acme/api#12") || !strings.Contains(w.out.String(), "started 1 Agent(s) on Board Tickets") {
		t.Fatalf("sweep output:\n%s\nstderr:\n%s", w.out, w.err)
	}
	if got := w.rows(`SELECT agent, platform FROM runs`); strings.Join(got, ",") != "pm|grok" {
		t.Fatalf("ledger: %v", got)
	}
	argv, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	text := string(argv)
	if !strings.HasPrefix(text, "-p\n") || !strings.Contains(text, "--permission-mode\ndontAsk\n") || !strings.Contains(text, "--sandbox\n") || !strings.Contains(text, "product manager") {
		t.Fatalf("agent argv:\n%s", text)
	}
	if strings.Contains(text, "--yolo") || strings.Contains(text, "bypassPermissions") {
		t.Fatalf("agent argv auto-approves:\n%s", text)
	}
	var status string
	p := w.gh.Projects[0]
	for _, o := range p.Options {
		if o.ID == p.Cards[0].StatusID {
			status = o.Name
		}
	}
	if status != "Refining" {
		t.Fatalf("card status %q", status)
	}
}

func TestWorkerExeUsesTheOneEnabledPlatform(t *testing.T) {
	e := &Env{}
	both := config.Config{Platforms: map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
		"grok":   {Enabled: true, Path: "/opt/grok/agent"},
	}}
	if _, _, err := workerExe(e, both); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatal(err)
	}
	exe, grok, err := workerExe(e, config.Config{Platforms: map[string]config.PlatformConfig{
		"claude": {Enabled: false, Path: "/usr/bin/claude"},
		"grok":   {Enabled: true, Path: "/opt/grok/agent"},
	}})
	if err != nil || !grok || exe != "/opt/grok/agent" {
		t.Fatalf("grok: exe %q grok %v err %v", exe, grok, err)
	}
	exe, grok, err = workerExe(e, config.Config{Platforms: map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
		"grok":   {Enabled: false, Path: "/opt/grok/agent"},
	}})
	if err != nil || grok || exe != "/usr/bin/claude" {
		t.Fatalf("claude: exe %q grok %v err %v", exe, grok, err)
	}
}
