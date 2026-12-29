package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github/githubtest"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

type initWorld struct {
	t       *testing.T
	home    string // SQUAD_HOME
	userDir string // the user's home, where launchd files go
	paths   config.Paths
	gh      *githubtest.Fake
	project *githubtest.Project
	env     *Env
	out     *lockedBuf
	errb    *lockedBuf
	sched   [][]string // schedule commands
	loaded  bool       // launchd job loaded
	schedEr error
}

const initToken = "ghp_init_token_must_stay_secret"

func newInitWorld(t *testing.T) *initWorld {
	t.Helper()
	w := &initWorld{t: t, out: &lockedBuf{}, errb: &lockedBuf{}}
	w.home = filepath.Join(t.TempDir(), "squad") // not yet created: init makes it
	w.userDir = t.TempDir()
	w.paths = config.PathsAt(w.home)
	w.gh = githubtest.New(initToken)
	t.Cleanup(w.gh.Close)
	w.project = w.gh.AddProject("acme", 1)
	w.gh.AddCard(w.project, githubtest.Card{Type: "ISSUE", Repo: "acme/api", Number: 1, Title: "keep me", State: "OPEN"}, "Todo")
	w.gh.AddRepo("acme/api", githubtest.Protection{Mode: "classic", Conversation: true})
	w.gh.ResetCounts()

	w.env = &Env{
		Stdin: strings.NewReader(""), Stdout: w.out, Stderr: w.errb,
		Getenv: func(k string) string {
			return map[string]string{"SQUAD_HOME": w.home, "PATH": "/usr/bin", "USER": "u", "ANTHROPIC_API_KEY": "sk-secret"}[k]
		},
		UserHome:     func() (string, error) { return w.userDir, nil },
		IsTerminal:   func() bool { return false },
		ReadPassword: func(string) (string, error) { return "", errors.New("no terminal") },
		GitHubBase:   w.gh.URL(),
		LookPath:     func(string) (string, error) { return "/usr/local/bin/claude", nil },
		Exec: func(_ context.Context, _ string, args []string, env []string) ([]byte, int, error) {
			for _, kv := range env {
				if strings.Contains(kv, "sk-secret") {
					t.Error("an API key reached a child process")
				}
			}
			switch strings.Join(args, " ") {
			case "auth status --json":
				return []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`), 0, nil
			case "--version":
				return []byte("2.1.233 (Claude Code)\n"), 0, nil
			}
			return nil, 127, errors.New("unexpected command")
		},
		GOOS: "darwin", UID: 501,
		Executable: func() (string, error) { return "/opt/squad/bin/squad", nil },
		ScheduleCmd: func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
			w.sched = append(w.sched, append([]string{name}, args...))
			if w.schedEr != nil {
				return nil, w.schedEr
			}
			if name == "launchctl" && len(args) > 0 {
				switch args[0] {
				case "print":
					if !w.loaded {
						return nil, errors.New("not loaded")
					}
				case "bootstrap":
					w.loaded = true
				case "bootout":
					w.loaded = false
				}
			}
			return nil, nil
		},
	}
	return w
}

func (w *initWorld) init(stdin string, args ...string) int {
	w.t.Helper()
	w.out.sb.Reset()
	w.errb.sb.Reset()
	w.env.Stdin = strings.NewReader(stdin)
	return Run(context.Background(), append([]string{"init"}, args...), w.env)
}

var baseArgs = []string{"--non-interactive", "--platforms", "claude", "--board", "acme/1", "--repos", "acme/api:go", "--agents", "implementation-go", "--token-stdin"}

func (w *initWorld) plist() string {
	return filepath.Join(w.userDir, "Library/LaunchAgents/com.weblogiko.squad.sweep.plist")
}

func (w *initWorld) hubConfig() api.ConfigResponse {
	w.t.Helper()
	s, err := hub.Open(w.paths.HubDB)
	if err != nil {
		w.t.Fatal(err)
	}
	defer s.Close()
	c, err := s.ActiveConfig()
	if err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *initWorld) assertNothingInstalled() {
	w.t.Helper()
	if _, err := os.Stat(w.paths.RunnerTokenFile); err == nil {
		w.t.Error("a token was saved although a check failed")
	}
	if _, err := os.Stat(w.plist()); err == nil {
		w.t.Error("the schedule was installed although a check failed")
	}
	for _, c := range w.sched {
		if c[0] == "launchctl" && c[1] == "bootstrap" {
			w.t.Error("launchctl bootstrap ran although a check failed")
		}
	}
	if _, err := os.Stat(w.paths.ConfigFile); err == nil {
		w.t.Error("host config written although a check failed")
	}
	if w.gh.Mutations != 0 {
		w.t.Error("GitHub was changed although a check failed")
	}
}

func TestInitFreshMachine(t *testing.T) {
	w := newInitWorld(t)
	if code := w.init(initToken+"\n", baseArgs...); code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, w.out, w.errb)
	}
	// The token is stored privately and never shown.
	if fi, err := os.Stat(w.paths.RunnerTokenFile); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", fi, err)
	}
	got, err := secrets.Read(w.paths.RunnerTokenFile)
	if err != nil || got.Reveal() != initToken {
		t.Fatalf("stored token wrong: %v", err)
	}
	if w.paths.RunnerTokenFile == w.paths.HubRunnerSecretFile {
		t.Fatal("the two secrets must be separate files")
	}
	all := w.out.String() + w.errb.String()
	if strings.Contains(all, initToken) {
		t.Fatal("the token was printed")
	}
	for _, f := range []string{w.paths.ConfigFile, w.paths.HubRunnerSecretFile, w.paths.HubDB} {
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), initToken) {
			t.Fatalf("token leaked into %s", f)
		}
	}
	for _, d := range []string{w.paths.Root, w.paths.SecretsDir} {
		if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %v", d, fi.Mode().Perm())
		}
	}

	// The Board has every mandatory column and cards kept their status.
	w.gh.Lock()
	names := map[string]bool{}
	for _, o := range w.project.Options {
		names[o.Name] = true
	}
	var kept string
	for _, o := range w.project.Options {
		if o.ID == w.project.Cards[0].StatusID {
			kept = o.Name
		}
	}
	w.gh.Unlock()
	for _, st := range []string{"Refining", "Ready", "In Review", "Needs Human", "In Progress", "Done", "Todo"} {
		if !names[st] {
			t.Errorf("column %q missing: %v", st, names)
		}
	}
	if names["To Do"] {
		t.Error("a duplicate 'To Do' was created next to GitHub's 'Todo'")
	}
	if kept != "Todo" {
		t.Fatalf("the existing card lost its status (now %q)", kept)
	}

	// The Hub config holds the Board mapping, repos and agents.
	c := w.hubConfig()
	if c.Version != 2 || c.Body.Board == nil || c.Body.Board.Columns["To Do"] != "Todo" || c.Body.Board.Columns["Ready"] != "Ready" ||
		len(c.Body.Repos) != 1 || c.Body.Repos[0].Stack != "go" || !c.Body.AgentEnabled("implementation-go") || c.Author != "host" {
		t.Fatalf("%+v", c)
	}
	host, _, err := config.Load(w.paths.ConfigFile)
	if err != nil || !host.Platforms["claude"].Enabled || host.Schedule.IntervalMinutes != 30 || host.RunTimeoutMinutes != config.DefaultRunTimeoutMinutes {
		t.Fatalf("host config: %+v %v", host, err)
	}
	if _, err := os.Stat(w.paths.HubRunnerSecretFile); err != nil {
		t.Fatal("the Hub-Runner secret must exist after init")
	}
	pl, err := os.ReadFile(w.plist())
	if err != nil || !strings.Contains(string(pl), "<integer>1800</integer>") || !strings.Contains(string(pl), w.home) {
		t.Fatalf("plist: %v\n%s", err, pl)
	}
}

func TestInitIsIdempotent(t *testing.T) {
	w := newInitWorld(t)
	if code := w.init(initToken+"\n", baseArgs...); code != 0 {
		t.Fatalf("first: %d %s %s", code, w.out, w.errb)
	}
	w.gh.ResetCounts()
	w.sched = nil
	before, _ := os.ReadFile(w.plist())

	// Second run: the stored token is reused; nothing is asked or written.
	if code := w.init("", "--non-interactive", "--board", "acme/1"); code != 0 {
		t.Fatalf("second: %d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	if strings.Contains(out, "[done]") {
		t.Fatalf("a second run changed something:\n%s", out)
	}
	for _, want := range []string{"[unchanged] GitHub token", "[unchanged] Board columns", "[unchanged] Hub configuration (version 2)", "[unchanged] Host configuration", "[unchanged] Schedule"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if w.gh.Mutations != 0 {
		t.Fatal("a second run wrote to GitHub")
	}
	if after, _ := os.ReadFile(w.plist()); string(after) != string(before) {
		t.Fatal("plist changed")
	}
	for _, c := range w.sched {
		if c[1] == "bootstrap" || c[1] == "bootout" {
			t.Fatalf("job reloaded: %v", w.sched)
		}
	}
	if w.hubConfig().Version != 2 {
		t.Fatal("a second run added a Hub config version")
	}
}

func TestInitChangesOnlyWhatDiffers(t *testing.T) {
	w := newInitWorld(t)
	w.gh.AddRepo("acme/web", githubtest.Protection{Mode: "classic", Conversation: true})
	if code := w.init(initToken+"\n", baseArgs...); code != 0 {
		t.Fatalf("%d %s %s", code, w.out, w.errb)
	}
	w.sched = nil
	if code := w.init("", "--non-interactive", "--interval", "10", "--repos", "acme/api:go,acme/web:ts"); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	out := w.out.String()
	for _, want := range []string{"[unchanged] GitHub token", "[unchanged] Board columns", "[done] Hub configuration: new version 3", "[done] Host configuration", "[done] Schedule (launchd): a Sweep every 10 minutes"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if pl, _ := os.ReadFile(w.plist()); !strings.Contains(string(pl), "<integer>600</integer>") {
		t.Fatalf("interval not updated:\n%s", pl)
	}
	files, _ := os.ReadDir(filepath.Dir(w.plist()))
	if len(files) != 1 {
		t.Fatalf("a second launchd job appeared: %v", files)
	}
	c := w.hubConfig()
	if len(c.Body.Repos) != 2 || !c.Body.AgentEnabled("implementation-go") {
		t.Fatalf("agents must be kept when --agents is not given: %+v", c.Body)
	}
}

func TestInitInstallsNothingWhenAnyCheckFails(t *testing.T) {
	cases := map[string]struct {
		prep   func(w *initWorld)
		args   []string
		stdin  string
		expect string
	}{
		"missing repo scope": {prep: func(w *initWorld) { s := "project"; w.gh.Scopes = &s }, expect: "repo and project scopes"},
		"no project scope":   {prep: func(w *initWorld) { s := "repo"; w.gh.Scopes = &s }, expect: "repo and project scopes"},
		"fine-grained":       {prep: func(w *initWorld) { w.gh.Scopes = nil }, expect: "fine-grained tokens are not supported"},
		"rejected token":     {stdin: "ghp_wrong\n", expect: "was not accepted"},
		"board not found":    {args: []string{"--board", "acme/9"}, expect: "cannot read the Board"},
		"unprotected repo": {prep: func(w *initWorld) { w.gh.AddRepo("acme/open", githubtest.Protection{Mode: "none"}) },
			args: []string{"--repos", "acme/open:go"}, expect: "check(s) failed"},
		"platform logged out": {prep: func(w *initWorld) {
			w.env.Exec = func(context.Context, string, []string, []string) ([]byte, int, error) {
				return []byte(`{"loggedIn":false}`), 1, nil
			}
		}, expect: "check(s) failed"},
		"no token offered": {stdin: "\n", expect: "does not look like"},
		"bad token shape":  {stdin: "two words\n", expect: "does not look like"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := newInitWorld(t)
			if tc.prep != nil {
				tc.prep(w)
			}
			stdin := tc.stdin
			if stdin == "" {
				stdin = initToken + "\n"
			}
			args := append(append([]string{}, baseArgs...), tc.args...)
			if code := w.init(stdin, args...); code != 1 {
				t.Fatalf("exit %d, want 1\n%s\n%s", code, w.out, w.errb)
			}
			if !strings.Contains(w.errb.String(), tc.expect) {
				t.Fatalf("stderr lacks %q:\n%s\n%s", tc.expect, w.out, w.errb)
			}
			shown := w.out.String() + w.errb.String()
			if strings.Contains(shown, "ghp_wrong") || strings.Contains(shown, initToken) {
				t.Fatal("a token was printed")
			}
			w.assertNothingInstalled()
		})
	}
}

func TestInitAcceptsAnAcknowledgedUnverifiableRepo(t *testing.T) {
	w := newInitWorld(t)
	w.gh.AddRepo("acme/free", githubtest.Protection{Mode: "forbidden"})
	args := append(append([]string{}, baseArgs...), "--repos", "acme/free:go")
	if code := w.init(initToken+"\n", args...); code != 1 {
		t.Fatalf("unacknowledged: %d", code)
	}
	args = append(args, "--ack-unprotected", "acme/free")
	if code := w.init(initToken+"\n", args...); code != 0 {
		t.Fatalf("acknowledged: %d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, _ := config.Load(w.paths.ConfigFile)
	if !host.IsAcknowledged("acme/free") {
		t.Fatalf("the acknowledgement must be stored on the host: %+v", host.Risk)
	}
	if c := w.hubConfig(); len(c.Body.Repos) != 1 {
		t.Fatalf("%+v", c.Body)
	}
}

func TestInitRunTimeoutFlag(t *testing.T) {
	w := newInitWorld(t)
	args := append(append([]string{}, baseArgs...), "--run-timeout", "90m")
	if code := w.init(initToken+"\n", args...); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, err := config.Load(w.paths.ConfigFile)
	if err != nil || host.RunTimeoutMinutes != 90 {
		t.Fatalf("%+v %v", host, err)
	}
	if code := w.init("", "--non-interactive", "--run-timeout", "6h"); code != 0 {
		t.Fatalf("update: %d\n%s\n%s", code, w.out, w.errb)
	}
	host, _, err = config.Load(w.paths.ConfigFile)
	if err != nil || host.RunTimeoutMinutes != 6*60 {
		t.Fatalf("updated %+v %v", host, err)
	}
}

func TestInitUsageErrors(t *testing.T) {
	w := newInitWorld(t)
	args := []string{"--non-interactive", "--platforms", "claude", "--board", "acme/1"}
	if code := w.init("", args...); code != 2 || !strings.Contains(w.errb.String(), "--token-stdin") {
		t.Fatalf("no token: %d %s", code, w.errb)
	}
	for name, a := range map[string][]string{
		"no board":      {"--non-interactive", "--token-stdin"},
		"bad board":     {"--non-interactive", "--board", "nonsense"},
		"bad platform":  {"--platforms", "gemini", "--board", "acme/1", "--non-interactive"},
		"two platforms": {"--platforms", "claude,grok", "--board", "acme/1", "--non-interactive"},
		"bad interval":  {"--interval", "1", "--board", "acme/1", "--non-interactive"},
		"bad timeout":   {"--run-timeout", "30s", "--board", "acme/1", "--non-interactive"},
		"extra arg":     {"extra"},
		"no terminal":   {"--board", "acme/1"},
		"dry run":       {"--dry-run"},
		"token flag":    {"--token", initToken, "--board", "acme/1"},
	} {
		if code := w.init("", a...); code != 2 {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
		if strings.Contains(w.errb.String(), initToken) {
			t.Errorf("%s: the token was echoed in an error", name)
		}
	}
}

func TestInitReplaceTokenOnlyWhenAsked(t *testing.T) {
	w := newInitWorld(t)
	if code := w.init(initToken+"\n", baseArgs...); code != 0 {
		t.Fatal(w.out, w.errb)
	}
	// Without --replace-token the stored token is used.
	if code := w.init("", "--non-interactive", "--board", "acme/1"); code != 0 {
		t.Fatalf("%d %s", code, w.errb)
	}
	// A new token is validated before it replaces the old one.
	if code := w.init("ghp_bad\n", "--non-interactive", "--board", "acme/1", "--token-stdin", "--replace-token"); code != 1 {
		t.Fatalf("%d", code)
	}
	if got, _ := secrets.Read(w.paths.RunnerTokenFile); got.Reveal() != initToken {
		t.Fatal("an invalid replacement token overwrote the good one")
	}
	w.gh.Token = "ghp_new_token_value"
	if code := w.init("ghp_new_token_value\n", "--non-interactive", "--board", "acme/1", "--token-stdin", "--replace-token"); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, w.out, w.errb)
	}
	if got, _ := secrets.Read(w.paths.RunnerTokenFile); got.Reveal() != "ghp_new_token_value" {
		t.Fatal("token not replaced")
	}
}

func TestInitScheduleFailureIsReportedAndRetryable(t *testing.T) {
	w := newInitWorld(t)
	w.schedEr = errors.New("launchctl exploded")
	if code := w.init(initToken+"\n", baseArgs...); code != 1 || !strings.Contains(w.errb.String(), "install the schedule") {
		t.Fatalf("%d %s", code, w.errb)
	}
	// Everything before the schedule is in place, so a retry only has to finish the job.
	w.schedEr = nil
	if code := w.init("", "--non-interactive", "--board", "acme/1"); code != 0 {
		t.Fatalf("retry: %d\n%s\n%s", code, w.out, w.errb)
	}
	if !strings.Contains(w.out.String(), "[done] Schedule") || strings.Contains(w.out.String(), "[done] Hub") {
		t.Fatalf("retry output:\n%s", w.out)
	}
}

func TestConfigStillCurrentRefusesANewerVersion(t *testing.T) {
	s, err := hub.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	active, err := s.ActiveConfig()
	if err != nil {
		t.Fatal(err)
	}
	st := &initState{store: s, active: active}
	if err := configStillCurrent(st); err != nil {
		t.Fatal(err)
	}
	next := active.Body
	next.Concurrency = 2
	if _, err := s.AddConfigVersion(next, "operator", ""); err != nil {
		t.Fatal(err)
	}
	err = configStillCurrent(st)
	if err == nil || err.Error() != "the config changed; run squad init again" {
		t.Fatalf("%v", err)
	}
}
