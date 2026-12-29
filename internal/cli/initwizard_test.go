package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// asTerminal makes the world look like a terminal. Each call to the hidden
// prompt returns the next token; prompts records what was asked.
func (w *initWorld) asTerminal(tokens ...string) *[]string {
	var prompts []string
	w.env.IsTerminal = func() bool { return true }
	w.env.Prompt = &scriptPrompter{e: w.env}
	w.env.ReadPassword = func(p string) (string, error) {
		prompts = append(prompts, p)
		if len(tokens) == 0 {
			return "", errors.New("unexpected token prompt")
		}
		t := tokens[0]
		tokens = tokens[1:]
		return t, nil
	}
	return &prompts
}

func answers(a ...string) string { return strings.Join(a, "\n") + "\n" }

// happy is a complete run: claude, the Board, one repo in Go, the Solo dev
// preset, the default interval, then yes.
var happy = answers("claude", "acme/1", "acme/api", "go", "", "2", "", "", "y")

func TestWizardFullRunGuidesEveryStepAndAppliesOnlyAfterConfirm(t *testing.T) {
	w := newInitWorld(t)
	prompts := w.asTerminal(initToken)
	if code := w.init(happy); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	for _, want := range []string{
		"Welcome to the Software Engineering Agentic Squad setup",
		"Step 1 of 8: Your AI tools", "Available providers: claude, grok",
		"Which AI tool should the Squad use?", "Name one. A Sweep launches that tool", "claude auth login",
		"Step 2 of 8: Your GitHub token", "https://github.com/settings/tokens/new", "`repo` and `project`", "never given to an AI tool",
		"Step 3 of 8: Your Project board", "https://github.com/orgs/acme/projects/3   ->  acme/3",
		"Step 4 of 8: Repositories to watch", "never be able to", "merge them", "Repository (owner/name) [continue]",
		"Step 5 of 8: Which agents to switch on", "Solo dev",
		"Step 6 of 8: How often to check",
		"Step 7 of 8: How long one agent may run", "squad config timeout",
		"Step 8 of 8: Review and confirm", "add columns: Refining, Ready, In Review, Needs Human",
		"Repository:    acme/api (go)", "Run timeout:   6h", "Apply these changes?",
		"All set. Next steps:", "squad user add <name>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("wizard output lacks %q", want)
		}
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "hidden") {
		t.Fatalf("token prompts: %v", *prompts)
	}
	if strings.Contains(out+w.errb.String(), initToken) {
		t.Fatal("the token was echoed")
	}
	if got, err := secrets.Read(w.paths.RunnerTokenFile); err != nil || got.Reveal() != initToken {
		t.Fatal("token not stored")
	}
	c := w.hubConfig()
	if c.Body.Board == nil || len(c.Body.Repos) != 1 || c.Body.Repos[0].Stack != "go" ||
		!c.Body.AgentEnabled("implementation-go") || !c.Body.AgentEnabled("reviewer-go") || c.Body.AgentEnabled("qa") {
		t.Fatalf("%+v", c.Body)
	}
	if _, err := os.Stat(w.plist()); err != nil {
		t.Fatal("schedule not installed")
	}
}

func TestWizardChangesNothingUntilConfirmed(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	if code := w.init(answers("claude", "acme/1", "acme/api", "go", "", "2", "", "", "n")); code != 0 {
		t.Fatalf("declining is not an error: %d\n%s", code, w.errb)
	}
	if !strings.Contains(w.out.String(), "nothing was changed") {
		t.Fatalf("%s", w.out)
	}
	w.assertNothingInstalled()
	if w.hubConfig().Version != 1 {
		t.Fatal("the Hub configuration changed before confirmation")
	}
}

func TestWizardRetriesABadTokenThenGivesUp(t *testing.T) {
	w := newInitWorld(t)
	prompts := w.asTerminal("ghp_wrong", "two words", initToken)
	if code := w.init(answers("claude", "acme/1", "", "", "", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if !strings.Contains(out, "That token didn't work") || !strings.Contains(out, "doesn't look like a token") || len(*prompts) != 3 {
		t.Fatalf("prompts %v\n%s", *prompts, out)
	}
	if strings.Contains(out, "ghp_wrong") {
		t.Fatal("a mistyped token was echoed")
	}

	w = newInitWorld(t)
	w.asTerminal("ghp_a", "ghp_b", "ghp_c")
	if code := w.init(answers("claude")); code != 1 || !strings.Contains(w.errb.String(), "no working GitHub token after 3 tries") {
		t.Fatalf("%d %s", code, w.errb)
	}
	w.assertNothingInstalled()
}

func TestWizardExplainsWrongTokenScopes(t *testing.T) {
	w := newInitWorld(t)
	s := "repo"
	w.gh.Scopes = &s
	w.asTerminal(initToken, initToken, initToken)
	if code := w.init(answers("claude")); code != 1 || !strings.Contains(w.out.String(), "needs the repo and project scopes; it has: repo") {
		t.Fatalf("%d\n%s", code, w.out)
	}
}

func TestWizardReasksForABadBoardAndBadRepoAndLanguage(t *testing.T) {
	w := newInitWorld(t)
	w.gh.AddRepo("acme/open", githubtest.Protection{Mode: "none"})
	w.asTerminal(initToken)
	in := answers("claude",
		"nonsense", "acme/9", "acme/1", // board: bad shape, not found, ok
		"nope", "acme/open", "acme/missing", // repo: bad shape, unprotected, not found
		"acme/api", "cobol", "go", "", // repo ok, bad language, ok, done
		"7", "2", "", "", "y") // agents: bad choice, preset 2
	if code := w.init(in); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	for _, want := range []string{"a Project looks like owner/number", "I couldn't open acme/9", "A repository looks like owner/name",
		"[FAIL] acme/open", "main is not protected", "[FAIL] acme/missing", "Please choose one of the listed answers."} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if c := w.hubConfig(); len(c.Body.Repos) != 1 || c.Body.Repos[0].FullName != "acme/api" {
		t.Fatalf("only the valid repo may be kept: %+v", c.Body.Repos)
	}
}

func TestWizardOffersToAcceptUnverifiableProtection(t *testing.T) {
	w := newInitWorld(t)
	w.gh.AddRepo("acme/free", githubtest.Protection{Mode: "forbidden"})
	w.asTerminal(initToken)
	// Decline first: the repo is not added. Then accept.
	in := answers("claude", "acme/1", "acme/free", "n", "acme/free", "y", "go", "", "1", "", "", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if !strings.Contains(out, "GitHub won't tell me whether acme/free is protected") || !strings.Contains(out, "the web UI can never change it") ||
		!strings.Contains(out, "protection unverified (risk accepted here)") {
		t.Fatalf("%s", out)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if !host.IsAcknowledged("acme/free") {
		t.Fatalf("%+v", host.Risk)
	}
}

func TestWizardHelpsWhenAnAIToolIsNotLoggedIn(t *testing.T) {
	w := newInitWorld(t)
	loggedIn := false
	w.env.Exec = func(_ context.Context, _ string, args []string, _ []string) ([]byte, int, error) {
		if strings.Join(args, " ") == "--version" {
			return []byte("2.1.233 (Claude Code)\n"), 0, nil
		}
		if loggedIn {
			return []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`), 0, nil
		}
		return []byte(`{"loggedIn":false}`), 1, nil
	}
	w.asTerminal(initToken)
	// First check fails; the user "logs in" (flip the switch) and presses Enter.
	orig := w.env.Exec
	w.env.Exec = func(c context.Context, p string, a []string, e []string) ([]byte, int, error) {
		out, code, err := orig(c, p, a, e)
		loggedIn = true // the next check will pass
		return out, code, err
	}
	if code := w.init(answers("claude", "retry", "acme/1", "", "1", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "claude isn't ready. Fix the problem above") {
		t.Fatalf("%s", w.out)
	}
}

func TestWizardCannotFinishWithoutAnAITool(t *testing.T) {
	w := newInitWorld(t)
	w.env.Exec = func(context.Context, string, []string, []string) ([]byte, int, error) {
		return []byte(`{"loggedIn":false}`), 1, nil
	}
	w.asTerminal(initToken)
	// Skip the only tool, then the input ends.
	code := w.init(answers("claude", "skip"))
	if code != 1 || !strings.Contains(w.out.String(), "No AI tool is ready yet") {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	w.assertNothingInstalled()
}

func TestWizardAsksForTheGrokPath(t *testing.T) {
	w := newInitWorld(t)
	var ran []string
	w.env.Exec = func(_ context.Context, path string, args []string, _ []string) ([]byte, int, error) {
		ran = append(ran, path+" "+strings.Join(args, " "))
		switch strings.Join(args, " ") {
		case "--version":
			return []byte("grok 2.0.15\n"), 0, nil
		case "status --format json":
			return []byte(`{"isAuthenticated":true}`), 0, nil
		}
		return nil, 127, errors.New("unexpected")
	}
	w.asTerminal(initToken)
	if code := w.init(answers("grok", "/opt/grok/agent", "acme/1", "", "1", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if !strings.Contains(out, "Available providers:") || !strings.Contains(out, "I couldn't find the Grok launcher") || len(ran) == 0 || !strings.HasPrefix(ran[0], "/opt/grok/agent ") {
		t.Fatalf("%v\n%s", ran, out)
	}
	if strings.Contains(out, "Found the agent command") {
		t.Fatal(out)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.Platforms["grok"].Path != "/opt/grok/agent" {
		t.Fatalf("%+v", host.Platforms)
	}
}

func TestWizardRerunKeepsEverythingAndChangesNothing(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	if code := w.init(happy); code != 0 {
		t.Fatalf("first: %d %s", code, w.errb)
	}
	prompts := w.asTerminal() // a re-run must not ask for the token again
	w.sched = nil
	// platforms Enter, keep token y, board Enter, keep repos y, no new repo, agents Enter (keep), interval Enter, timeout Enter, confirm y
	if code := w.init(answers("", "y", "", "y", "", "", "", "", "y")); code != 0 {
		t.Fatalf("rerun: %d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if len(*prompts) != 0 || strings.Contains(out, "[done]") || !strings.Contains(out, "I already have a GitHub token stored") {
		t.Fatalf("prompts %v\n%s", *prompts, out)
	}
	if w.hubConfig().Version != 2 {
		t.Fatal("a re-run added a config version")
	}
	if c := w.hubConfig(); !c.Body.AgentEnabled("implementation-go") {
		t.Fatal("agents were lost")
	}
}

func TestWizardAddsASecondBoardWithoutCopyingRepos(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	if code := w.init(happy); code != 0 {
		t.Fatalf("first: %d\n%s\n%s", code, w.out, w.errb)
	}
	w.gh.AddRepo("acme/web", githubtest.Protection{Mode: "classic", Conversation: true})
	w.gh.AddProject("acme", 2)
	w.asTerminal()
	// keep platform, keep token, name the new Project, keep the first and add,
	// attach only acme/web, keep agents, keep interval, keep timeout, confirm.
	in := answers("", "y", "acme/2", "y", "acme/web", "javascript", "", "", "", "", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("add: %d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	for _, want := range []string{
		"Boards already set up: acme/1.",
		"Keep acme/1 and add this Project as another Board?",
		"acme/1: acme/api (unchanged)",
		"Project board: acme/1 (unchanged): acme/api",
		"Project board: acme/2: acme/web",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Currently on this Board") {
		t.Fatal("a Board just added must not suggest another Board's repos")
	}
	c := w.hubConfig()
	if c.Body.Board != nil || len(c.Body.Boards) != 2 {
		t.Fatalf("%+v", c.Body)
	}
	if len(c.Body.Boards[0].Repos) != 1 || c.Body.Boards[0].Repos[0] != "acme/api" || len(c.Body.Boards[1].Repos) != 1 || c.Body.Boards[1].Repos[0] != "acme/web" {
		t.Fatalf("attachments %+v", c.Body.Boards)
	}
	if len(c.Body.Repos) != 2 || c.Body.Repos[0].Stack != "go" || c.Body.Repos[1].FullName != "acme/web" || c.Body.Repos[1].Stack != "javascript" {
		t.Fatalf("squad repos %+v", c.Body.Repos)
	}
}

func TestWizardReplacesAStoredTokenThatStoppedWorking(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	if code := w.init(happy); code != 0 {
		t.Fatal(w.out, w.errb)
	}
	w.gh.Token = "ghp_rotated_token"
	w.asTerminal("ghp_rotated_token")
	if code := w.init(answers("", "", "y", "", "", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "no longer works") {
		t.Fatalf("%s", w.out)
	}
	if got, _ := secrets.Read(w.paths.RunnerTokenFile); got.Reveal() != "ghp_rotated_token" {
		t.Fatal("token not replaced")
	}
}

func TestAgentPresets(t *testing.T) {
	got := strings.Join(agentsFor(2, []string{"go", "python", "go"}), ",")
	if got != "implementation-go,reviewer-go,implementation-python,reviewer-python" {
		t.Fatal(got)
	}
	if g := agentsFor(3, []string{"go"}); g[len(g)-1] != "qa" {
		t.Fatal(g)
	}
	if g := strings.Join(agentsFor(4, nil), ","); g != "qa,pm,product-owner,architect" {
		t.Fatal(g)
	}
}

func TestWizardAcceptsATildePathWhenNothingIsInstalled(t *testing.T) {
	w := newInitWorld(t)
	dir := w.userDir + "/bin"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real := dir + "/agent"
	if err := os.WriteFile(real, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.env.Exec = func(_ context.Context, path string, args []string, _ []string) ([]byte, int, error) {
		switch strings.Join(args, " ") {
		case "--version":
			if path == real {
				return []byte("grok 2.0.15\n"), 0, nil
			}
			return []byte("2026.12.04-3564be9\n"), 0, nil
		case "status --format json":
			return []byte(`{"isAuthenticated":true}`), 0, nil
		}
		return nil, 127, errors.New("unexpected")
	}
	w.asTerminal(initToken)
	if code := w.init(answers("grok", "~/bin/agent", "acme/1", "", "1", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.Platforms["grok"].Path != real {
		t.Fatalf("typed path was not accepted: %+v", host.Platforms)
	}
}

func TestWizardAcceptsAPathTypedAfterAFailedCheck(t *testing.T) {
	w := newInitWorld(t)
	good := "/opt/real/agent"
	w.env.Exec = func(_ context.Context, path string, args []string, _ []string) ([]byte, int, error) {
		switch strings.Join(args, " ") {
		case "--version":
			if path == good {
				return []byte("grok 2.0.15\n"), 0, nil
			}
			return []byte("2026.12.04-3564be9\n"), 0, nil
		case "status --format json":
			return []byte(`{"isAuthenticated":true}`), 0, nil
		}
		return nil, 127, errors.New("unexpected")
	}
	w.asTerminal(initToken)
	// After a failed check the user chooses Enter a path, then types the path.
	if code := w.init(answers("grok", "/opt/not-grok", "path", good, "acme/1", "", "1", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "isn't ready") {
		t.Fatal(w.out.String())
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.Platforms["grok"].Path != good {
		t.Fatalf("retry path was not accepted: %+v", host.Platforms)
	}
}

func TestWizardUsesTheGrokLauncherItFinds(t *testing.T) {
	w := newInitWorld(t)
	dir := w.userDir + "/.local/bin"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real := dir + "/agent"
	if err := os.WriteFile(real, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	w.env.Exec = func(_ context.Context, path string, args []string, _ []string) ([]byte, int, error) {
		switch strings.Join(args, " ") {
		case "--version":
			if path == real {
				return []byte("grok 2.0.15 (c886b8920efa)\n"), 0, nil
			}
			return []byte("2026.12.04-3564be9\n"), 0, nil
		case "status --format json":
			return []byte(`{"isAuthenticated":true}`), 0, nil
		}
		return nil, 127, errors.New("unexpected")
	}
	w.asTerminal(initToken)
	// No path answer: a found launcher is used without asking.
	if code := w.init(answers("grok", "acme/1", "", "1", "", "", "y")); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if strings.Contains(out, "I couldn't find the Grok launcher") || strings.Contains(out, "Found the agent command") {
		t.Fatal(out)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.Platforms["grok"].Path != real {
		t.Fatalf("%+v", host.Platforms)
	}
}

func TestWizardQuitStopsWithoutChangingAnything(t *testing.T) {
	cases := map[string][]string{
		"at the first question": {"quit"},
		"as a short q":          {"q"},
		"after the board":       {"claude", "acme/1", "exit"},
		"at the final confirm":  {"claude", "acme/1", "", "1", "", "quit"},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			w := newInitWorld(t)
			w.asTerminal(initToken)
			code := w.init(answers(in...))
			if code != 0 || !strings.Contains(w.out.String(), "stopped. Nothing was changed") {
				t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
			}
			w.assertNothingInstalled()
		})
	}
}

func TestWizardQuitAtTheTokenPrompt(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal("quit")
	code := w.init(answers("claude"))
	if code != 0 || !strings.Contains(w.out.String(), "stopped. Nothing was changed") {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	w.assertNothingInstalled()
}

func TestWizardBackReturnsToThePreviousStepAndKeepsAnswers(t *testing.T) {
	w := newInitWorld(t)
	prompts := w.asTerminal(initToken)
	// board: back (to the token step), keep the token, then carry on as in happy.
	in := answers("claude", "back", "y", "acme/1", "acme/api", "go", "", "2", "", "", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	if len(*prompts) != 1 {
		t.Fatalf("the token was asked for %d times; going back must keep it", len(*prompts))
	}
	if !strings.Contains(w.out.String(), "You already gave me a working token") {
		t.Fatal(w.out.String())
	}
	if strings.Count(w.out.String(), "Step 2 of 8") != 2 {
		t.Fatalf("step 2 should be shown twice:\n%s", w.out)
	}
}

func TestWizardBackKeepsRepositoriesAlreadyAdded(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	// Add a repo, go back to the board, accept it, keep the repo, finish.
	in := answers("claude", "acme/1", "acme/api", "go", "back", "", "y", "", "2", "", "", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "Currently: acme/api") {
		t.Fatal(w.out.String())
	}
	if c := w.hubConfig(); len(c.Body.Repos) != 1 || c.Body.Repos[0].FullName != "acme/api" || c.Body.Repos[0].Stack != "go" {
		t.Fatalf("%+v", c.Body.Repos)
	}
}

func TestWizardBackAtTheFirstQuestionSaysSo(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	if code := w.init(answers("back", "claude", "acme/1", "acme/api", "go", "", "2", "", "", "y")); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "nothing to go back to") {
		t.Fatal(w.out.String())
	}
}

func TestWizardBackFromTheConfirmationChangesNothingUntilYes(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	// At the confirmation go back to the run timeout, change it, then confirm.
	in := answers("claude", "acme/1", "", "1", "", "", "back", "90m", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.RunTimeoutMinutes != 90 {
		t.Fatalf("timeout %d\n%s", host.RunTimeoutMinutes, w.out)
	}
}

func TestWizardSetsTheAgentRunTimeout(t *testing.T) {
	w := newInitWorld(t)
	w.asTerminal(initToken)
	in := answers("claude", "acme/1", "", "1", "", "90m", "y")
	if code := w.init(in); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if host.RunTimeoutMinutes != 90 {
		t.Fatalf("timeout %d\n%s", host.RunTimeoutMinutes, w.out)
	}
}

func TestWizardShowsBackAndQuitOnEveryScreenAndPrompt(t *testing.T) {
	w := newInitWorld(t)
	prompts := w.asTerminal(initToken)
	if code := w.init(happy); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if n := strings.Count(out, "(on a list, b goes back and q quits; on a typed question, type back or quit)"); n != wizardSteps {
		t.Fatalf("%d of %d step screens show the hint", n, wizardSteps)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "Minutes between checks") || strings.Contains(l, "How long one agent may run [") || strings.Contains(l, "Which Project?") {
			if !strings.Contains(l, "(back, quit): ") {
				t.Errorf("prompt without the hint: %q", l)
			}
		}
		if strings.Contains(l, "Apply these changes?") || strings.Contains(l, "Which AI tool should the Squad use?") {
			if !strings.Contains(l, "b back · q quit") {
				t.Errorf("select without the hint: %q", l)
			}
		}
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "(back, quit)") {
		t.Fatalf("token prompt: %v", *prompts)
	}
}
