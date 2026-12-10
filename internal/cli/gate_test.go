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

// A fake claude with an Architect gate. As the reviewer it asks for changes on
// its first look and approves after that; as the gate it says go, or no_go
// when a file named nogo sits next to it; the implementer saves its prompt.
const fakeGateAgent = "#!/bin/sh\n" + cliVersionLine + `d="$(dirname "$0")"
case "$2" in
*"acting as a gate"*)
  if [ -f "$d/nogo" ]; then
    v='{"decision":"no_go","summary":"Out of scope.","reasons":["not in the ticket"]}'
  else
    v='{"decision":"go","summary":"Only the test.","accepted":["add a test only"]}'
  fi
  echo '{"type":"result","subtype":"success","is_error":false,"result":"gated","total_cost_usd":0.02,"usage":{"input_tokens":5,"output_tokens":6},"structured_output":'"$v"'}'
  ;;
*"code reviewer"*)
  if [ -f "$d/reviewed" ]; then
    v='{"verdict":"approved","summary":"Good now."}'
  else
    touch "$d/reviewed"
    v='{"verdict":"changes_requested","summary":"Needs work.","findings":["rewrite the module","add a test"]}'
  fi
  echo '{"type":"result","subtype":"success","is_error":false,"result":"reviewed","total_cost_usd":0.02,"usage":{"input_tokens":5,"output_tokens":6},"structured_output":'"$v"'}'
  ;;
*)
  printf '%s' "$2" > "$d/impl-prompt"
  echo "more" >> notes.txt
  echo '{"type":"result","subtype":"success","is_error":false,"result":"Added a test.","total_cost_usd":0.05,"usage":{"input_tokens":7,"output_tokens":8}}'
  ;;
esac
`

// gateWorld sets up a remote with a squad branch, a fake claude and a Hub that
// has the Architect enabled when enableArchitect is true.
func gateWorld(t *testing.T, enableArchitect bool) (w *world, root, bare, sha string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	w = newWorld(t)
	root, _ = filepath.EvalSymlinks(t.TempDir())
	bare = filepath.Join(root, "git", "acme", "api.git")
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
	sha = git(t, seed, "rev-parse", "HEAD")

	exe := filepath.Join(root, "claude")
	os.WriteFile(exe, []byte(fakeGateAgent), 0o755)
	host, _, _ := config.Load(w.paths.ConfigFile)
	host.Platforms["claude"] = config.PlatformConfig{Enabled: true, Path: exe}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	w.setHubConfig(func(c *api.ConfigBody) {
		c.EnabledAgents = []string{"implementation-go", "reviewer"}
		if enableArchitect {
			c.EnabledAgents = append(c.EnabledAgents, "architect")
		}
		c.Concurrency = 1
	})
	w.env.GitBase = "file://" + filepath.Join(root, "git")
	w.env.CacheDir = filepath.Join(root, "cache")

	repo := w.gh.Repos["acme/api"]
	repo.Issues = []githubtest.Issue{{Number: 12, Title: "Add a feature", Body: "Please."}}
	return w, root, bare, sha
}

func squadPR(sha string, comments ...githubtest.Comment) githubtest.PR {
	push := "<!-- squad:v1 agent=implementation kind=push round=1 sha=" + sha + " -->\n\nChanges pushed."
	cs := append([]githubtest.Comment{{Author: "squad-bot", Body: push, At: "2026-12-06T10:00:00Z"}}, comments...)
	return githubtest.PR{Number: 1, Title: "Add a feature", Author: "squad-bot", Head: "squad/acme-api-12", Base: "main", HeadSHA: sha, Rollup: "SUCCESS",
		Body: "Implements acme/api#12.", Comments: cs}
}

func TestSweepSendsAReviewersChangeRequestThroughTheArchitectGateBeforeImplementation(t *testing.T) {
	w, root, bare, sha := gateWorld(t, true)
	repo := w.gh.Repos["acme/api"]
	repo.PRs = []githubtest.PR{squadPR(sha)}
	last := func() (trail.Header, string) {
		c := w.gh.Repos["acme/api"].PRs[0].Comments
		h, _ := trail.Parse(c[len(c)-1].Body)
		return h, c[len(c)-1].Body
	}
	sweep := func(n int) {
		t.Helper()
		if code := w.sweep(); code != 0 {
			t.Fatalf("sweep %d: exit %d\n%s\n%s", n, code, w.out, w.err)
		}
	}

	// Sweep 1: the Reviewer asks for changes.
	sweep(1)
	if h, _ := last(); h.Agent != trail.Reviewer || h.Verdict != trail.ChangesRequested {
		t.Fatalf("%+v", h)
	}

	// Sweep 2: the Architect gates the request; no Implementation Run yet.
	sweep(2)
	if !strings.Contains(w.out.String(), "1 Architect gate(s)") || !strings.Contains(w.out.String(), "0 revision(s)") {
		t.Fatalf("sweep 2:\n%s", w.out)
	}
	h, body := last()
	if h.Agent != trail.Architect || h.Kind != trail.KindGate || h.Verdict != trail.Go || h.Round != 2 || h.SHA != sha || !strings.Contains(body, "- add a test only") {
		t.Fatalf("%+v\n%s", h, body)
	}
	if got := strings.Join(w.rows(`SELECT agent, status FROM runs ORDER BY started_at`), ","); got != "reviewer|succeeded,architect|succeeded" {
		t.Fatalf("ledger: %v", got)
	}
	if newSHA := git(t, bare, "rev-parse", "refs/heads/squad/acme-api-12"); newSHA != sha {
		t.Fatal("the branch was pushed before the gate's go was acted on")
	}

	// Sweep 3: Implementation acts, with the accepted list in its feedback
	// next to the Reviewer's raw findings.
	sweep(3)
	if !strings.Contains(w.out.String(), "0 review(s), 1 revision(s)") {
		t.Fatalf("sweep 3:\n%s", w.out)
	}
	prompt, err := os.ReadFile(filepath.Join(root, "impl-prompt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rewrite the module", "add a test only", "it is authoritative", "<gate-"} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the Implementation prompt lacks %q:\n%s", want, prompt)
		}
	}
	if h, _ := last(); h.Agent != trail.Implementation || h.Kind != trail.KindPush || h.Round != 2 {
		t.Fatalf("%+v", h)
	}
	if got := strings.Join(w.rows(`SELECT agent, status FROM runs ORDER BY started_at`), ","); got != "reviewer|succeeded,architect|succeeded,implementation-go|succeeded" {
		t.Fatalf("ledger: %v", got)
	}
	if es, _ := os.ReadDir(filepath.Join(root, "cache", "work")); len(es) != 0 {
		t.Fatalf("worktrees left: %v", es)
	}
}

func TestSweepWaitsForAHumanWhenTheArchitectDeclinesAHumanComment(t *testing.T) {
	w, root, _, sha := gateWorld(t, true)
	os.WriteFile(filepath.Join(root, "nogo"), nil, 0o644)
	repo := w.gh.Repos["acme/api"]
	repo.PRs = []githubtest.PR{squadPR(sha, githubtest.Comment{Author: "alice", Association: "OWNER", Body: "Rewrite it all in Rust.", At: "2026-12-06T11:00:00Z"})}

	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	c := repo.PRs[0].Comments
	h, body := func() (trail.Header, string) { h, _ := trail.Parse(c[len(c)-1].Body); return h, c[len(c)-1].Body }()
	if h.Agent != trail.Architect || h.Verdict != trail.NoGo || !strings.Contains(body, "- not in the ticket") {
		t.Fatalf("%+v\n%s", h, body)
	}

	// The next Sweep waits for a human: no Run is started.
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "0 review(s), 0 revision(s), 0 waiting, 1 need a human") {
		t.Fatalf("%s", w.out)
	}
	// The Hub is told, every Sweep, so the PR stays on its Needs Human page.
	if got := w.rows(`SELECT count(*) FROM events WHERE kind = 'pr.needs-human' AND ticket = 'acme/api#1'`); got[0] != "1" {
		t.Fatalf("pr.needs-human events: %v", got)
	}
	// The gate entry says how far the Architect had read, so a comment posted
	// while it worked is not taken as judged.
	if !strings.Contains(c[len(c)-1].Body, " covers=") {
		t.Fatalf("the gate entry does not record what it covered:\n%s", c[len(c)-1].Body)
	}
	if got := strings.Join(w.rows(`SELECT agent, status FROM runs`), ","); got != "architect|succeeded" {
		t.Fatalf("ledger: %v", got)
	}

	// A later human comment reopens the question: the Architect gates again.
	repo.PRs[0].Comments = append(repo.PRs[0].Comments, githubtest.Comment{Author: "alice", Association: "OWNER", Body: "Please do it anyway.", At: "2099-01-01T00:00:00Z"})
	os.Remove(filepath.Join(root, "nogo"))
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if got := strings.Join(w.rows(`SELECT agent FROM runs ORDER BY started_at`), ","); got != "architect,architect" {
		t.Fatalf("ledger: %v", got)
	}
}

func TestSweepSkipsTheGateWhenTheArchitectIsNotEnabled(t *testing.T) {
	w, root, _, sha := gateWorld(t, false)
	repo := w.gh.Repos["acme/api"]
	repo.PRs = []githubtest.PR{squadPR(sha, githubtest.Comment{Author: "alice", Association: "OWNER", Body: "Please add a test.", At: "2026-12-06T11:00:00Z"})}
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "0 review(s), 1 revision(s)") || strings.Contains(w.out.String(), "1 Architect gate(s)") {
		t.Fatalf("%s", w.out)
	}
	if got := strings.Join(w.rows(`SELECT agent FROM runs`), ","); got != "implementation-go" {
		t.Fatalf("ledger: %v", got)
	}
	if _, err := os.Stat(filepath.Join(root, "impl-prompt")); err != nil {
		t.Fatal(err)
	}
}
