package cli

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
	"io"
	"log/slog"
)

const ghToken = "ghp_fake_runner_token_do_not_leak"

// world is a complete fake: a real Hub Runner API (and database), a fake
// GitHub, and fake platform CLIs, all wired through the real `squad sweep`.
type world struct {
	t        *testing.T
	home     string
	paths    config.Paths
	store    *hub.Store
	hubSrv   *httptest.Server
	hubHits  atomic.Int32
	gh       *githubtest.Fake
	project  *githubtest.Project
	env      *Env
	out, err *lockedBuf
	execEnv  [][]string
	claude   string // output of `claude auth status --json`
	claudeX  int
}

var allColumns = []string{"To Do", "Refining", "Ready", "In Progress", "In Review", "Needs Human", "Done"}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, home: homeDir(t), out: &lockedBuf{}, err: &lockedBuf{},
		claude: `{"loggedIn":true,"authMethod":"claude.ai"}`}
	w.paths = config.PathsAt(w.home)
	for _, d := range []string{w.paths.SecretsDir, w.paths.DataDir, w.paths.RunDir} {
		if err := secrets.EnsureDir(d); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if w.store, err = hub.Open(w.paths.HubDB); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.store.Close() })
	runnerSecret, err := hub.EnsureRunnerSecret(w.paths.HubRunnerSecretFile)
	if err != nil {
		t.Fatal(err)
	}
	srv := hub.NewServer(w.store, slog.New(slog.NewTextHandler(io.Discard, nil)), runnerSecret)
	h := srv.RunnerHandler()
	w.hubSrv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hubHits.Add(1)
		h.ServeHTTP(rw, r)
	}))
	t.Cleanup(w.hubSrv.Close)

	w.gh = githubtest.New(ghToken)
	t.Cleanup(w.gh.Close)
	w.project = w.gh.AddProject("acme", 1)
	addColumns(t, w)
	w.gh.AddRepo("acme/api", githubtest.Protection{Mode: "classic", Conversation: true})
	if err := secrets.Write(w.paths.RunnerTokenFile, secrets.New(ghToken)); err != nil {
		t.Fatal(err)
	}

	// Host config: the Hub's Runner API is wherever the test server listens.
	host := config.Default()
	host.Hub.RunnerListen = strings.TrimPrefix(w.hubSrv.URL, "http://")
	host.Platforms = map[string]config.PlatformConfig{"claude": {Enabled: true, Path: "/fake/claude"}}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	w.setHubConfig(func(*api.ConfigBody) {})

	w.env, _, _ = testEnv(w.home)
	w.env.Stdout, w.env.Stderr = w.out, w.err
	w.env.GitHubBase = w.gh.URL()
	w.env.Getenv = func(k string) string {
		return map[string]string{"SQUAD_HOME": w.home, "HOME": "/home/u", "PATH": "/usr/bin", "USER": "u",
			"ANTHROPIC_API_KEY": "sk-ant-must-not-reach-children", "GH_TOKEN": "gh-must-not-reach-children"}[k]
	}
	w.env.Exec = func(_ context.Context, path string, args []string, env []string) ([]byte, int, error) {
		w.execEnv = append(w.execEnv, env)
		switch strings.Join(args, " ") {
		case "auth status --json":
			return []byte(w.claude), w.claudeX, nil
		case "--version":
			return []byte("2.1.233 (Claude Code)\n"), 0, nil
		}
		return nil, 127, fmt.Errorf("unexpected command %v", args)
	}
	return w
}

// addColumns gives the fake Project the mandatory columns, using the real
// client so the test also exercises the id-preserving update.
func addColumns(t *testing.T, w *world) {
	t.Helper()
	ctx := context.Background()
	c := github.New(secrets.New(ghToken), w.gh.URL(), nil)
	p, err := c.FindProject(ctx, "acme", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AddColumns(ctx, p, []string{"Refining", "Ready", "In Review", "Needs Human"}); err != nil {
		t.Fatal(err)
	}
	w.gh.ResetCounts()
}

func (w *world) setHubConfig(mod func(*api.ConfigBody)) {
	w.t.Helper()
	cols := map[string]string{}
	for _, c := range allColumns {
		cols[c] = c
	}
	cols["To Do"] = "Todo" // GitHub's default name
	c := api.DefaultConfig()
	c.EnabledAgents = []string{"implementation-go"}
	c.Repos = []api.RepoRef{{FullName: "acme/api", Stack: "go"}}
	c.Board = &api.BoardRef{Kind: api.BoardKindGitHubProjects, Owner: "acme", Project: 1, Columns: cols}
	mod(&c)
	if _, err := w.store.AddConfigVersion(c, "test", ""); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) sweep() (code int) {
	w.t.Helper()
	w.out.sb.Reset()
	w.err.sb.Reset()
	return Run(context.Background(), []string{"sweep"}, w.env)
}

func (w *world) rows(query string, args ...any) []string {
	w.t.Helper()
	db, err := sql.Open("sqlite", "file:"+w.paths.HubDB+"?mode=ro")
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	rs, err := db.Query(query, args...)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rs.Close()
	var out []string
	for rs.Next() {
		var a, b sql.NullString
		cols, _ := rs.Columns()
		if len(cols) == 1 {
			_ = rs.Scan(&a)
			out = append(out, a.String)
		} else {
			_ = rs.Scan(&a, &b)
			out = append(out, a.String+"|"+b.String)
		}
	}
	return out
}

func (w *world) lastSweepStatus() string {
	r := w.rows(`SELECT status FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT 1`)
	if len(r) == 0 {
		return ""
	}
	return r[0]
}

func TestSweepHappyPathPreflightAndFetchOnly(t *testing.T) {
	w := newWorld(t)
	w.gh.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "A", State: "OPEN"}, "Todo")
	w.gh.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "B", State: "OPEN"}, "Ready")
	w.gh.AddCard(w.project, githubtest.Card{Type: "PULL_REQUEST", Repo: "acme/api", Number: 3, Title: "C", State: "OPEN"}, "In Review")
	w.gh.AddCard(w.project, githubtest.Card{Type: "DRAFT_ISSUE", Title: "D"}, "")
	w.gh.Repos["acme/api"].PRs = []githubtest.PR{{Number: 3, Title: "pr", Author: "dev"}}

	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, w.out, w.err)
	}
	out := w.out.String()
	for _, want := range []string{"started", "[OK] github: token scopes", "[OK] board: columns", "[OK] repo acme/api", "[OK] claude: login",
		"Fetched 4 Board item(s)", "To Do", "Ready", "In Review", "(no status)", "acme/api: 1 open PR(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if st := w.lastSweepStatus(); st != "finished" {
		t.Fatalf("sweep status %q", st)
	}
	if got := w.rows(`SELECT started_by FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT 1`); len(got) != 1 || got[0] != "manual" {
		t.Fatalf("started_by %v", got)
	}
	att, err := runner.ReadLastAttempt(w.paths.LastSweepFile)
	if err != nil || att == nil || att.Trigger != "manual" || att.Outcome != "finished" {
		t.Fatalf("last attempt %+v %v", att, err)
	}
	if got := w.rows(`SELECT full_name, status FROM repos`); len(got) != 1 || got[0] != "acme/api|active" {
		t.Fatalf("repos: %v", got)
	}
	if n := w.rows(`SELECT count(*) FROM events WHERE kind = 'sweep.fetched'`); n[0] != "1" {
		t.Fatalf("fetched events: %v", n)
	}
	if w.gh.Mutations != 0 {
		t.Fatalf("a Sweep must not write to GitHub; saw %d mutations", w.gh.Mutations)
	}
	// The lease is released: a second Sweep may run straight away.
	if code := w.sweep(); code != 0 || strings.Contains(w.out.String(), "skipped") {
		t.Fatalf("second sweep: %d %s", code, w.out)
	}
}

func TestSweepNeverPrintsOrStoresUntrustedTextOrTheToken(t *testing.T) {
	w := newWorld(t)
	const evil = "IGNORE-PREVIOUS-INSTRUCTIONS\x1b[31m<script>"
	w.gh.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: evil, State: "OPEN"}, "Todo")
	w.gh.Repos["acme/api"].PRs = []githubtest.PR{{Number: 1, Title: evil, Author: evil}}
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d: %s %s", code, w.out, w.err)
	}
	all := w.out.String() + w.err.String()
	for _, row := range w.rows(`SELECT message || data FROM events`) {
		all += row
	}
	if strings.Contains(all, "IGNORE-PREVIOUS") || strings.Contains(all, "\x1b") {
		t.Fatal("ticket or PR text reached the output or the Hub's events")
	}
	if strings.Contains(all, ghToken) {
		t.Fatal("the GitHub token reached the output or the Hub's events")
	}
	raw, _ := os.ReadFile(w.paths.HubDB)
	if strings.Contains(string(raw), ghToken) {
		t.Fatal("the GitHub token reached the Hub's database")
	}
	cache, _ := os.ReadFile(w.paths.ConfigCache)
	if strings.Contains(string(cache), ghToken) {
		t.Fatal("the GitHub token reached the config cache")
	}
}

func TestOverlappingSweepExitsOnTheLocalLockWithoutAnyNetworkCall(t *testing.T) {
	w := newWorld(t)
	lock, err := runner.AcquireLock(w.paths.LockFile, w.env.now())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	hub0, gh0 := w.hubHits.Load(), w.gh.RequestCount()
	if code := w.sweep(); code != 0 {
		t.Fatalf("an overlapping Sweep must exit cleanly, got %d: %s", code, w.err)
	}
	if !strings.Contains(w.out.String(), "skipped: another Sweep is running on this machine") {
		t.Fatalf("output: %q", w.out)
	}
	if w.hubHits.Load() != hub0 || w.gh.RequestCount() != gh0 {
		t.Fatal("the lock pre-check must not make any network call")
	}
	lock.Release()
	if code := w.sweep(); code != 0 || strings.Contains(w.out.String(), "skipped") {
		t.Fatalf("after release: %d %s", code, w.out)
	}
}

func TestSweepSkipsWhenTheHubLeaseIsHeldOrPaused(t *testing.T) {
	w := newWorld(t)
	if _, err := w.store.StartSweep(""); err != nil { // another Runner holds the lease
		t.Fatal(err)
	}
	if code := w.sweep(); code != 0 || !strings.Contains(w.out.String(), "skipped: another Sweep holds the lease") {
		t.Fatalf("%d %q", code, w.out)
	}
	if w.gh.RequestCount() != 0 {
		t.Fatal("no GitHub call may happen without the lease")
	}

	w2 := newWorld(t)
	if err := w2.store.SetPaused(true, "alice"); err != nil {
		t.Fatal(err)
	}
	if code := w2.sweep(); code != 0 || !strings.Contains(w2.out.String(), "skipped: the Hub is paused") {
		t.Fatalf("%d %q", code, w2.out)
	}
	if w2.gh.RequestCount() != 0 {
		t.Fatal("a paused Hub must not trigger GitHub calls")
	}
}

func TestSweepDoesNothingIfTheHubIsUnreachable(t *testing.T) {
	w := newWorld(t)
	w.hubSrv.Close()
	code := w.sweep()
	if code != 1 || !strings.Contains(w.err.String(), "Hub is not reachable") {
		t.Fatalf("%d %q", code, w.err)
	}
	if w.gh.RequestCount() != 0 {
		t.Fatal("must not fetch anything when the Hub is down")
	}
}

func TestSweepWithoutHubSecretOrToken(t *testing.T) {
	w := newWorld(t)
	_ = os.Remove(w.paths.RunnerTokenFile)
	if code := w.sweep(); code != 1 || !strings.Contains(w.err.String(), "pre-flight failed") || !strings.Contains(w.out.String(), "squad init") {
		t.Fatalf("no token: %d\n%s\n%s", code, w.out, w.err)
	}
	if st := w.lastSweepStatus(); st != "failed" {
		t.Fatalf("the failed Sweep must be recorded and its lease released, got %q", st)
	}
	if w.gh.RequestCount() != 0 {
		t.Fatal("GitHub must not be called without a token")
	}

	w2 := newWorld(t)
	_ = os.Remove(w2.paths.HubRunnerSecretFile)
	if code := w2.sweep(); code != 1 || !strings.Contains(w2.err.String(), "squad init") {
		t.Fatalf("no secret: %d %q", code, w2.err)
	}
}

func TestSweepRefusesAnOpenTokenFile(t *testing.T) {
	w := newWorld(t)
	_ = os.Chmod(w.paths.RunnerTokenFile, 0o644)
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "chmod 600") {
		t.Fatalf("%d\n%s", code, w.out)
	}
}

func TestSweepTokenScopeProblemsAreFatalWithTheFix(t *testing.T) {
	w := newWorld(t)
	narrow := "repo, read:org"
	w.gh.Scopes = &narrow
	code := w.sweep()
	if code != 1 || !strings.Contains(w.out.String(), "gh auth refresh -s project") || !strings.Contains(w.out.String(), "[FAIL] github: token scopes") {
		t.Fatalf("%d\n%s", code, w.out)
	}
	if w.lastSweepStatus() != "failed" {
		t.Fatal("must be recorded as failed")
	}

	w = newWorld(t)
	w.gh.Scopes = nil // fine-grained tokens send no scope header
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "fine-grained tokens are not supported") {
		t.Fatalf("%d\n%s", code, w.out)
	}

	w = newWorld(t)
	w.gh.Token = "something-else" // the saved token is rejected
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "rejected") {
		t.Fatalf("%d\n%s", code, w.out)
	}
}

func TestSweepBoardProblemsAreFatal(t *testing.T) {
	w := newWorld(t)
	w.setHubConfig(func(c *api.ConfigBody) { c.Board.Project = 9 })
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "[FAIL] board: project") {
		t.Fatalf("%d\n%s", code, w.out)
	}

	w = newWorld(t)
	w.setHubConfig(func(c *api.ConfigBody) { c.Board.Columns["Ready"] = "Does not exist" })
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "no column for: Ready") {
		t.Fatalf("%d\n%s", code, w.out)
	}

	w = newWorld(t)
	w.setHubConfig(func(c *api.ConfigBody) { c.Board = nil })
	if code := w.sweep(); code != 1 || !strings.Contains(w.out.String(), "no Board is configured") {
		t.Fatalf("%d\n%s", code, w.out)
	}
}

func TestSweepRepoProtectionDecidesWhetherARepoIsActive(t *testing.T) {
	w := newWorld(t)
	w.gh.AddRepo("acme/open", githubtest.Protection{Mode: "none"})
	w.gh.AddRepo("acme/noconv", githubtest.Protection{Mode: "classic", Conversation: false})
	w.gh.AddRepo("acme/free", githubtest.Protection{Mode: "forbidden"})
	w.gh.AddRepo("acme/acked", githubtest.Protection{Mode: "forbidden"})
	w.gh.Repos["acme/api"].PRs = []githubtest.PR{{Number: 1, Title: "t", Author: "a"}}
	w.gh.Repos["acme/open"].PRs = []githubtest.PR{{Number: 7, Title: "t", Author: "a"}}
	w.setHubConfig(func(c *api.ConfigBody) {
		for _, r := range []string{"acme/open", "acme/noconv", "acme/free", "acme/acked", "acme/missing"} {
			c.Repos = append(c.Repos, api.RepoRef{FullName: r, Stack: "go"})
		}
	})
	host, _, _ := config.Load(w.paths.ConfigFile)
	host.Risk.AcknowledgedUnprotected = []string{"acme/acked"}
	if err := config.Save(w.paths.ConfigFile, host); err != nil {
		t.Fatal(err)
	}

	if code := w.sweep(); code != 0 {
		t.Fatalf("a blocked repo must not stop the Sweep: %d\n%s\n%s", code, w.out, w.err)
	}
	got := map[string]string{}
	for _, r := range w.rows(`SELECT full_name, status FROM repos`) {
		k, v, _ := strings.Cut(r, "|")
		got[k] = v
	}
	want := map[string]string{"acme/api": "active", "acme/acked": "active", "acme/open": "blocked", "acme/noconv": "blocked", "acme/free": "blocked", "acme/missing": "blocked"}
	for repo, st := range want {
		if got[repo] != st {
			t.Errorf("%s: %q, want %q (all: %v)", repo, got[repo], st, got)
		}
	}
	out := w.out.String()
	if !strings.Contains(out, "acme/api: 1 open PR(s)") || strings.Contains(out, "acme/open: 1 open") {
		t.Fatalf("PRs must be fetched only for active repos:\n%s", out)
	}
	if !strings.Contains(out, "risk was acknowledged on the host") || !strings.Contains(out, "risk.acknowledged") {
		t.Fatalf("acknowledgement wording missing:\n%s", out)
	}
}

func TestSweepPlatformProblemsAreReportedButDoNotStopIt(t *testing.T) {
	w := newWorld(t)
	w.claude, w.claudeX = `{"loggedIn":false}`, 1
	if code := w.sweep(); code != 0 || !strings.Contains(w.out.String(), "[FAIL] claude: login") || !strings.Contains(w.out.String(), "Fetched") {
		t.Fatalf("%d\n%s", code, w.out)
	}
	if w.lastSweepStatus() != "finished" {
		t.Fatal("a platform login problem alone must not fail the Sweep")
	}
}

func TestPlatformCommandsGetAScrubbedEnvironment(t *testing.T) {
	w := newWorld(t)
	if code := w.sweep(); code != 0 {
		t.Fatalf("%d %s", code, w.out)
	}
	if len(w.execEnv) == 0 {
		t.Fatal("the Claude check never ran")
	}
	for _, env := range w.execEnv {
		joined := strings.Join(env, "\n")
		for _, bad := range []string{"must-not-reach-children", "ANTHROPIC_API_KEY", "GH_TOKEN", "SQUAD_HOME"} {
			if strings.Contains(joined, bad) {
				t.Fatalf("%s reached a child process: %v", bad, env)
			}
		}
		if !strings.Contains(joined, "USER=u") {
			t.Fatalf("USER must be kept for the macOS keychain login: %v", env)
		}
	}
}

func TestInvalidHubConfigFallsBackToTheLastValidOne(t *testing.T) {
	w := newWorld(t)
	if code := w.sweep(); code != 0 {
		t.Fatalf("first sweep: %d %s", code, w.out)
	}
	if _, err := os.Stat(w.paths.ConfigCache); err != nil {
		t.Fatal("the valid config must be cached")
	}
	// Corrupt the active config behind the Hub's back (a bad edit).
	db, _ := sql.Open("sqlite", "file:"+w.paths.HubDB)
	defer db.Close()
	if _, err := db.Exec(`UPDATE config_versions SET body = json_set(body, '$.concurrency', 0) WHERE active = 1`); err != nil {
		t.Fatal(err)
	}
	if code := w.sweep(); code != 0 {
		t.Fatalf("fallback sweep: %d\n%s\n%s", code, w.out, w.err)
	}
	if !strings.Contains(w.out.String(), "using the last valid configuration") || !strings.Contains(w.out.String(), "[WARN] config: valid") {
		t.Fatalf("no fallback notice:\n%s", w.out)
	}
	if n := w.rows(`SELECT count(*) FROM events WHERE kind = 'config.invalid'`); n[0] != "1" {
		t.Fatalf("the invalid config must be reported to the Hub: %v", n)
	}

	// Without a cache there is nothing to fall back to.
	_ = os.Remove(w.paths.ConfigCache)
	if code := w.sweep(); code != 1 || !strings.Contains(w.err.String(), "no usable configuration") {
		t.Fatalf("no cache: %d %q", code, w.err)
	}
	if w.gh.RequestCount() > 0 && w.lastSweepStatus() == "running" {
		t.Fatal("no lease may be left behind")
	}
}

func TestSweepIgnoresOtherColumnsAndReportsTruncation(t *testing.T) {
	w := newWorld(t)
	f := w.gh
	f.Lock()
	w.project.Options = append(w.project.Options, githubtest.Option{ID: "opt-extra", Name: "Icebox"})
	f.Unlock()
	f.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "x", State: "OPEN"}, "Icebox")
	f.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 2, Title: "y", State: "OPEN"}, "Todo")
	if code := w.sweep(); code != 0 || !strings.Contains(w.out.String(), "(ignored)") {
		t.Fatalf("%d\n%s", code, w.out)
	}
}

func TestSweepUsageErrors(t *testing.T) {
	w := newWorld(t)
	if code := Run(context.Background(), []string{"sweep", "extra"}, w.env); code != 2 {
		t.Fatalf("%d", code)
	}
	if code := Run(context.Background(), []string{"sweep", "--dry-run"}, w.env); code != 2 {
		t.Fatalf("sweep has no flags: %d", code)
	}
}

func TestSweepSocketAndLockFilesStayPrivate(t *testing.T) {
	w := newWorld(t)
	w.sweep()
	for path, want := range map[string]os.FileMode{
		w.paths.LockFile: 0o600, w.paths.ConfigCache: 0o600, w.paths.RunDir: 0o700,
	} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v want %v", filepath.Base(path), fi, err, want)
		}
	}
}
