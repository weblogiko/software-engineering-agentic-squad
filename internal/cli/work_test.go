package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/trail"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// cliVersionLine answers `exe --version` and exits before a fake records a run.
// Unset SQUAD_CLI_VERSION reports Claude Code 2.1.233.
const cliVersionLine = "if [ \"$1\" = --version ]; then printf '%s\\n' \"${SQUAD_CLI_VERSION:-2.1.233 (Claude Code)}\"; exit 0; fi\n"

// A fake claude: as the reviewer it asks for changes on its first look and
// approves after that; as the implementer it edits a file.
const fakeAgent = "#!/bin/sh\n" + cliVersionLine + `case "$2" in
*"code reviewer"*)
  if [ -f "$(dirname "$0")/reviewed" ]; then
    v='{"verdict":"approved","summary":"Good now."}'
  else
    touch "$(dirname "$0")/reviewed"
    v='{"verdict":"changes_requested","summary":"Needs a test.","findings":["add a test"]}'
  fi
  echo '{"type":"result","subtype":"success","is_error":false,"result":"reviewed","total_cost_usd":0.02,"usage":{"input_tokens":5,"output_tokens":6},"structured_output":'"$v"'}'
  ;;
*)
  echo "more" >> notes.txt
  echo '{"type":"result","subtype":"success","is_error":false,"result":"Added a test.","total_cost_usd":0.05,"usage":{"input_tokens":7,"output_tokens":8}}'
  ;;
esac
`

func TestSweepReviewsAndRevisesASquadPRThroughTheHub(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	w := newWorld(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())

	// The remote already holds a squad branch with one commit.
	bare := filepath.Join(root, "git", "acme", "api.git")
	seed := filepath.Join(root, "seed")
	git(t, root, "init", "--bare", "--quiet", "-b", "main", bare)
	git(t, root, "init", "--quiet", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("hi\n"), 0o644)
	git(t, seed, "add", ".")
	git(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "init")
	git(t, seed, "push", "--quiet", bare, "main")
	git(t, seed, "checkout", "--quiet", "-b", "squad/acme-api-12")
	os.WriteFile(filepath.Join(seed, "feature.go"), []byte("package x\n"), 0o644)
	git(t, seed, "add", ".")
	git(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "feature")
	git(t, seed, "push", "--quiet", bare, "squad/acme-api-12")
	sha := git(t, seed, "rev-parse", "HEAD")

	exe := filepath.Join(root, "claude")
	os.WriteFile(exe, []byte(fakeAgent), 0o755)

	host, _, _ := config.Load(w.paths.ConfigFile)
	host.Platforms["claude"] = config.PlatformConfig{Enabled: true, Path: exe}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	w.setHubConfig(func(c *api.ConfigBody) {
		c.EnabledAgents = []string{"implementation-go", "reviewer"}
		c.Concurrency = 1
	})
	w.env.GitBase = "file://" + filepath.Join(root, "git")
	w.env.CacheDir = filepath.Join(root, "cache")

	repo := w.gh.Repos["acme/api"]
	repo.Issues = []githubtest.Issue{{Number: 12, Title: "Add a feature", Body: "Please."}}
	push := "<!-- squad:v1 agent=implementation kind=push round=1 sha=" + sha + " -->\n\nChanges pushed."
	repo.PRs = []githubtest.PR{
		{Number: 1, Title: "Add a feature", Author: "squad-bot", Head: "squad/acme-api-12", Base: "main", HeadSHA: sha, Rollup: "SUCCESS",
			Body: "Implements acme/api#12.", Comments: []githubtest.Comment{{Author: "squad-bot", Body: push, At: "2026-12-06T10:00:00Z"}}},
		// Someone else's PR on a lookalike branch, and a PR that merely claims a ticket, are left alone.
		{Number: 2, Title: "x", Author: "mallory", Head: "squad/acme-api-13", Base: "main", Body: "Implements acme/api#13."},
		{Number: 3, Title: "y", Author: "squad-bot", Head: "squad/acme-api-99", Base: "main", Body: "Implements acme/api#13."},
	}

	// Sweep 1: the Reviewer asks for changes.
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "1 review(s), 0 revision(s)") {
		t.Fatalf("sweep 1:\n%s", w.out)
	}
	last := func() (trail.Header, string) {
		c := w.gh.Repos["acme/api"].PRs[0].Comments
		h, _ := trail.Parse(c[len(c)-1].Body)
		return h, c[len(c)-1].Body
	}
	if h, body := last(); h.Agent != trail.Reviewer || h.Verdict != trail.ChangesRequested || h.SHA != sha || !strings.Contains(body, "add a test") {
		t.Fatalf("%+v\n%s", h, body)
	}
	if got := w.rows(`SELECT agent, status FROM runs ORDER BY started_at`); strings.Join(got, ",") != "reviewer|succeeded" {
		t.Fatalf("ledger: %v", got)
	}

	// Sweep 2: the Implementation Agent revises on the same branch and PR.
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "0 review(s), 1 revision(s)") {
		t.Fatalf("sweep 2:\n%s", w.out)
	}
	newSHA := git(t, bare, "rev-parse", "refs/heads/squad/acme-api-12")
	if newSHA == sha {
		t.Fatal("the revision was not pushed")
	}
	if h, _ := last(); h.Agent != trail.Implementation || h.Kind != trail.KindPush || h.Round != 2 || h.SHA != newSHA {
		t.Fatalf("%+v", h)
	}
	if n := len(w.gh.Repos["acme/api"].PRs); n != 3 {
		t.Fatalf("a revision must not open a new PR: %d", n)
	}

	// Sweep 3: GitHub now reports the new head; the Reviewer approves.
	w.gh.Repos["acme/api"].PRs[0].HeadSHA = newSHA
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if h, _ := last(); h.Verdict != trail.Approved || h.SHA != newSHA {
		t.Fatalf("%+v", h)
	}

	// Sweep 4: approved with green CI; nothing left but a human's merge.
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "0 review(s), 0 revision(s), 1 waiting") {
		t.Fatalf("sweep 4:\n%s", w.out)
	}
	if got := w.rows(`SELECT agent, status FROM runs ORDER BY started_at`); strings.Join(got, ",") != "reviewer|succeeded,implementation-go|succeeded,reviewer|succeeded" {
		t.Fatalf("ledger: %v", got)
	}
	// Cost reached the ledger, and nothing was left behind.
	if got := w.rows(`SELECT COUNT(*) FROM run_usage WHERE usd_estimated > 0 AND measured = 1`); got[0] != "3" {
		t.Fatalf("usage: %v", got)
	}
	if es, _ := os.ReadDir(filepath.Join(root, "cache", "work")); len(es) != 0 {
		t.Fatalf("worktrees left: %v", es)
	}
	if strings.Contains(w.out.String()+w.err.String(), ghToken) {
		t.Fatal("the token was printed")
	}
}

func TestSweepDoesNotRunAgentsTheHubHasNotEnabled(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	w := newWorld(t) // enabled_agents has only implementation-go
	repo := w.gh.Repos["acme/api"]
	sha := strings.Repeat("a", 40)
	repo.Issues = []githubtest.Issue{{Number: 12, Title: "T", Body: "b"}}
	repo.PRs = []githubtest.PR{{Number: 1, Author: "squad-bot", Head: "squad/acme-api-12", Base: "main", HeadSHA: sha, Rollup: "SUCCESS", Body: "Implements acme/api#12.",
		Comments: []githubtest.Comment{{Author: "squad-bot", Body: "<!-- squad:v1 agent=implementation kind=push round=1 sha=" + sha + " -->", At: "2026-12-06T10:00:00Z"}}}}
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "[refused] reviewer") || len(w.rows(`SELECT id FROM runs`)) != 0 {
		t.Fatalf("%s", w.out)
	}
}

func TestSweepStartsAnImplementationRunFromAReadyCardAndMovesItToInReview(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	w := newWorld(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	bare := filepath.Join(root, "git", "acme", "api.git")
	seed := filepath.Join(root, "seed")
	git(t, root, "init", "--bare", "--quiet", "-b", "main", bare)
	git(t, root, "init", "--quiet", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("hi\n"), 0o644)
	git(t, seed, "add", ".")
	git(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "init")
	git(t, seed, "push", "--quiet", bare, "main")

	exe := filepath.Join(root, "claude")
	os.WriteFile(exe, []byte(fakeAgent), 0o755)
	host, _, _ := config.Load(w.paths.ConfigFile)
	host.Platforms["claude"] = config.PlatformConfig{Enabled: true, Path: exe}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	w.env.GitBase = "file://" + filepath.Join(root, "git")
	w.env.CacheDir = filepath.Join(root, "cache")

	repo := w.gh.Repos["acme/api"]
	repo.Branch = "main"
	repo.Issues = []githubtest.Issue{
		{Number: 12, Title: "Add a feature", Body: "Please."},
		{Number: 13, Title: "Blocked one", Body: "later"},
		{Number: 14, Title: "Not ready", Body: "idea"},
	}
	p := w.gh.Projects[0]
	w.gh.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 12, Title: "Add a feature", State: "OPEN"}, "Ready")
	w.gh.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 13, Title: "Blocked one", State: "OPEN", Blockers: []string{"acme/api#12"}}, "Ready")
	w.gh.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 14, Title: "Not ready", State: "OPEN"}, "Refining")

	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "started 1 Agent(s) on Board Tickets") || !strings.Contains(w.out.String(), "[not dispatched] acme/api#13") {
		t.Fatalf("%s", w.out)
	}
	if len(repo.PRs) != 1 || repo.PRs[0].Head != "squad/acme-api-12" || repo.PRs[0].Base != "main" || !strings.Contains(repo.PRs[0].Body, "Implements acme/api#12.") {
		t.Fatalf("PRs: %+v", repo.PRs)
	}
	if got := w.rows(`SELECT agent, status FROM runs`); strings.Join(got, ",") != "implementation-go|succeeded" {
		t.Fatalf("ledger: %v", got)
	}
	status := map[int]string{}
	for _, c := range p.Cards {
		for _, o := range p.Options {
			if o.ID == c.StatusID {
				status[c.Number] = o.Name
			}
		}
	}
	if status[12] != "In Review" || status[13] != "Ready" || status[14] != "Refining" {
		t.Fatalf("cards: %v", status)
	}

	// The next Sweep does not start a second first Run for the same Ticket: it
	// belongs to PR routing now (here, the Reviewer is not enabled, so nothing runs).
	w.gh.Projects[0].Cards[0].StatusID = "" // pretend the card move did not stick
	for _, o := range p.Options {
		if o.Name == "Ready" {
			w.gh.Projects[0].Cards[0].StatusID = o.ID
		}
	}
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if got := w.rows(`SELECT agent FROM runs WHERE agent = 'implementation-go'`); len(got) != 1 || len(repo.PRs) != 1 {
		t.Fatalf("a second first Run started: %v, PRs %d", got, len(repo.PRs))
	}
}

func TestSweepRunsThePMOnAToDoCard(t *testing.T) {
	w := newWorld(t)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	exe := filepath.Join(root, "claude")
	pmAnswer := `{"decision":"split","summary":"Two parts.","children":[{"repo":"acme/api","title":"Part one","body":"Do it.","role":"PO"}]}`
	script := "#!/bin/sh\n" + cliVersionLine + "case \"$2\" in\n*\"product manager\"*)\n  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"total_cost_usd\":0.01,\"usage\":{\"input_tokens\":1,\"output_tokens\":2},\"structured_output\":" + pmAnswer + "}'\n  ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	host.Platforms["claude"] = config.PlatformConfig{Enabled: true, Path: exe}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	w.setHubConfig(func(c *api.ConfigBody) { c.EnabledAgents = []string{"pm"}; c.Concurrency = 1 })
	w.env.CacheDir = filepath.Join(root, "cache")

	repo := w.gh.Repos["acme/api"]
	repo.Issues = []githubtest.Issue{{Number: 12, Title: "Add a feature", Body: "Please."}}
	p := w.gh.Projects[0]
	w.gh.AddCard(p, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 12, Title: "Add a feature", State: "OPEN"}, "Todo")

	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "started 1 Agent(s) on Board Tickets") {
		t.Fatalf("%s", w.out)
	}
	if got := w.rows(`SELECT agent, status FROM runs`); strings.Join(got, ",") != "pm|succeeded" {
		t.Fatalf("ledger: %v", got)
	}
	if len(repo.Issues) != 2 || repo.Issues[1].Parent != "acme/api#12" {
		t.Fatalf("issues: %+v", repo.Issues)
	}
	status := map[int]string{}
	for _, c := range p.Cards {
		for _, o := range p.Options {
			if o.ID == c.StatusID {
				status[c.Number] = o.Name
			}
		}
	}
	// The parent is parked (this Board has no Planned column) and the child waits for the PO.
	if status[12] != "In Progress" || status[13] != "Refining" {
		t.Fatalf("cards: %v", status)
	}
}
