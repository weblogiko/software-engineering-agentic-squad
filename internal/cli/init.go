package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/schedule"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// initFlags are the answers `squad init` can take on the command line. A flag
// that is not given keeps whatever is already set up, so running init again
// changes only what the user asks to change.
type initFlags struct {
	nonInteractive bool
	platforms      string
	claudePath     string
	cursorPath     string
	board          string
	repos          string
	agents         string
	interval       int
	ackUnprotected string
	tokenStdin     bool
	replaceToken   bool
}

// initUI reads answers and prints progress. Prompts happen only on a terminal.
type initUI struct {
	e     *Env
	in    *bufio.Reader
	ask   bool // may prompt
	token bool // stdin is reserved for the token
}

func (u *initUI) say(format string, a ...any) { fmt.Fprintf(u.e.Stdout, format+"\n", a...) }

func (u *initUI) line(question, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(u.e.Stdout, "%s [%s]: ", question, def)
	} else {
		fmt.Fprintf(u.e.Stdout, "%s: ", question)
	}
	s, err := u.in.ReadString('\n')
	if err != nil && s == "" {
		return "", errors.New("no answer (end of input)")
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return def, nil
	}
	return s, nil
}

// runInit is `squad init`: it sets up this machine, and is safe to run again.
// It checks everything first, makes only the changes that are missing, and
// installs the schedule last, so a machine that fails a check never starts
// running Sweeps.
func runInit(ctx context.Context, e *Env, args []string) error {
	var f initFlags
	fs := newFlagSet("init", e)
	fs.BoolVar(&f.nonInteractive, "non-interactive", false, "never prompt; take every answer from flags and stdin")
	fs.StringVar(&f.platforms, "platforms", "", "AI platforms to use, comma separated (claude, cursor)")
	fs.StringVar(&f.claudePath, "claude-path", "", "absolute path of the claude CLI (default: look it up on PATH)")
	fs.StringVar(&f.cursorPath, "cursor-path", "", "absolute path of the real Cursor CLI (required for cursor)")
	fs.StringVar(&f.board, "board", "", "GitHub Project as owner/number, for example acme/1")
	fs.StringVar(&f.repos, "repos", "", "monitored repos, comma separated owner/name[:stack]")
	fs.StringVar(&f.agents, "agents", "", "Agents to enable, comma separated (empty keeps the current list)")
	fs.IntVar(&f.interval, "interval", 0, "minutes between Sweeps (default 30, minimum 2)")
	fs.StringVar(&f.ackUnprotected, "ack-unprotected", "", "repos whose branch protection cannot be verified but you accept anyway")
	fs.BoolVar(&f.tokenStdin, "token-stdin", false, "read the GitHub token from the first line of stdin")
	fs.BoolVar(&f.replaceToken, "replace-token", false, "ask for a new GitHub token even if one is stored")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErr("takes no arguments")
	}
	p, err := e.Paths()
	if err != nil {
		return err
	}
	if err := p.CheckSeparation(); err != nil {
		return err
	}
	u := &initUI{e: e, in: bufio.NewReader(e.Stdin), token: f.tokenStdin}
	u.ask = !f.nonInteractive && !f.tokenStdin && e.IsTerminal != nil && e.IsTerminal()

	for _, d := range []string{p.Root, p.SecretsDir, p.DataDir, p.RunDir, p.LogsDir} {
		if err := secrets.EnsureDir(d); err != nil {
			return err
		}
	}
	host, hostExists, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	newHost := host
	newHost.Platforms = map[string]config.PlatformConfig{}
	for k, v := range host.Platforms {
		newHost.Platforms[k] = v
	}
	newHost.Risk.AcknowledgedUnprotected = append([]string{}, host.Risk.AcknowledgedUnprotected...)

	// ---- 1. Gather answers (no changes yet) ----
	if err := gatherHost(u, f, &newHost); err != nil {
		return err
	}
	// The Hub config as it is now, to keep what the flags do not change.
	store, err := hub.Open(p.HubDB)
	if err != nil {
		return err
	}
	defer store.Close()
	active, err := store.ActiveConfig()
	if err != nil {
		return err
	}
	want := cloneConfig(active.Body)
	if err := gatherHubConfig(u, f, &want); err != nil {
		return err
	}
	if want.Board == nil {
		return usageErr("a Board is required: pass --board owner/number")
	}

	// ---- 2. Check everything (reads only) ----
	u.say("Checking this machine:")
	var problems []string
	fail := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	report := func(c api.Check) {
		u.say("  [%s] %s%s", strings.ToUpper(c.Status), c.Name, detail(c.Detail))
		if c.Status == api.CheckFail {
			fail("%s", c.Name)
		}
	}

	env := runenv.Scrubbed(e.Getenv, runenv.Options{})
	run, lookPath := e.Exec, e.LookPath
	if run == nil {
		run = platform.OSExec(os.TempDir())
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	enabled := 0
	for _, name := range config.KnownPlatforms {
		pc, ok := newHost.Platforms[name]
		if !ok || !pc.Enabled {
			continue
		}
		enabled++
		var cs []api.Check
		switch name {
		case "claude":
			cs = platform.Claude(ctx, run, lookPath, pc.Path, env)
		case "cursor":
			cs = platform.Cursor(ctx, run, pc.Path, env)
		}
		for _, c := range cs {
			report(c)
		}
	}
	if enabled == 0 {
		return usageErr("enable at least one AI platform: --platforms claude,cursor")
	}

	token, tokenIsNew, err := obtainToken(ctx, u, f, p, e)
	if err != nil {
		return err
	}
	gh := github.New(token, e.GitHubBase, nil)
	viewer, err := gh.Viewer(ctx)
	if err != nil {
		return fmt.Errorf("the GitHub token was not accepted: %w", err)
	}
	u.say("  [OK] github: token: valid for %s", oneLineText(viewer.Login))
	switch {
	case !viewer.HasScopeHeader:
		return errors.New("fine-grained tokens are not supported in M1; create a classic token with the repo and project scopes")
	case !viewer.HasScope("repo") || !viewer.HasScope("project"):
		return fmt.Errorf("the token needs the repo and project scopes; it has: %s", strings.Join(viewer.Scopes, ", "))
	}
	u.say("  [OK] github: token scopes: repo and project")

	proj, err := gh.FindProject(ctx, want.Board.Owner, want.Board.Project)
	if err != nil {
		return fmt.Errorf("cannot read the Board (%s project %d): %w", want.Board.Owner, want.Board.Project, err)
	}
	u.say("  [OK] board: project: %s project %d is readable", oneLineText(proj.Owner), proj.Number)

	for _, r := range want.Repos {
		report(runner.CheckRepo(ctx, gh, newHost, r.FullName))
	}
	if len(want.Repos) == 0 {
		u.say("  [WARN] repos: none are monitored yet; add some with --repos")
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d check(s) failed, so nothing was installed: %s", len(problems), strings.Join(problems, "; "))
	}

	// ---- 3. Apply, each step only if something differs ----
	u.say("Setting up:")
	if tokenIsNew {
		if err := secrets.Write(p.RunnerTokenFile, token); err != nil {
			return fmt.Errorf("save the GitHub token: %w", err)
		}
		u.say("  [done] GitHub token saved to %s (mode 0600; never shown, never sent to an AI)", p.RunnerTokenFile)
	} else {
		u.say("  [unchanged] GitHub token")
	}

	cols, created, err := ensureColumns(ctx, gh, proj)
	if err != nil {
		return err
	}
	if len(created) > 0 {
		u.say("  [done] Board: added column(s) %s (existing cards keep their status)", strings.Join(created, ", "))
	} else {
		u.say("  [unchanged] Board columns")
	}
	want.Board.Columns = cols

	if err := want.Validate(); err != nil {
		return fmt.Errorf("the resulting Hub configuration is invalid: %w", err)
	}
	if !reflect.DeepEqual(normalise(want), normalise(active.Body)) {
		v, err := store.AddConfigVersion(want, "host", "squad init")
		if err != nil {
			return err
		}
		u.say("  [done] Hub configuration: new version %d", v)
	} else {
		u.say("  [unchanged] Hub configuration (version %d)", active.Version)
	}

	if _, err := hub.EnsureRunnerSecret(p.HubRunnerSecretFile); err != nil {
		return err
	}
	if changed, err := saveHost(p.ConfigFile, host, hostExists, newHost); err != nil {
		return err
	} else if changed {
		u.say("  [done] Host configuration: %s", p.ConfigFile)
	} else {
		u.say("  [unchanged] Host configuration")
	}

	// ---- 4. The schedule goes in last ----
	exe := ""
	if e.Executable != nil {
		exe, err = e.Executable()
	} else {
		exe, err = os.Executable()
	}
	if err != nil {
		return fmt.Errorf("find the squad binary: %w", err)
	}
	home, err := e.UserHome()
	if err != nil {
		return err
	}
	goos := e.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	uid := e.UID
	if uid == 0 && goos == runtime.GOOS {
		uid = os.Getuid()
	}
	cmd := e.ScheduleCmd
	if cmd == nil {
		cmd = schedule.OSCmd
	}
	res, err := schedule.Install(ctx, schedule.Spec{
		Exe: exe, SquadHome: p.Root, LogsDir: p.LogsDir, IntervalMinutes: newHost.Schedule.IntervalMinutes,
		Home: home, UID: uid, GOOS: goos,
	}, cmd)
	if err != nil {
		return fmt.Errorf("install the schedule: %w", err)
	}
	if res.Changed {
		u.say("  [done] Schedule (%s): a Sweep every %d minutes", res.Method, newHost.Schedule.IntervalMinutes)
	} else {
		u.say("  [unchanged] Schedule (%s): a Sweep every %d minutes", res.Method, newHost.Schedule.IntervalMinutes)
	}
	u.say("Done. Start the Hub with `squad hub serve`; add a login with `squad user add <name>`.")
	return nil
}

func detail(d string) string {
	if d == "" {
		return ""
	}
	return ": " + oneLineText(d)
}

func oneLineText(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// gatherHost applies the flags (and prompts) to the host-only settings.
func gatherHost(u *initUI, f initFlags, h *config.Config) error {
	if f.interval != 0 {
		h.Schedule.IntervalMinutes = f.interval
	}
	if f.platforms == "" && u.ask {
		anyOn := false
		for _, p := range h.Platforms {
			anyOn = anyOn || p.Enabled
		}
		if !anyOn {
			a, err := u.line("AI platforms to use (claude, cursor)", "claude")
			if err != nil {
				return err
			}
			f.platforms = a
		}
	}
	if f.platforms != "" {
		for k := range h.Platforms {
			pc := h.Platforms[k]
			pc.Enabled = false
			h.Platforms[k] = pc
		}
		for _, name := range splitList(f.platforms) {
			known := false
			for _, k := range config.KnownPlatforms {
				known = known || k == name
			}
			if !known {
				return usageErr("unknown platform %q (known: %s)", name, strings.Join(config.KnownPlatforms, ", "))
			}
			pc := h.Platforms[name]
			pc.Enabled = true
			h.Platforms[name] = pc
		}
	}
	if f.claudePath != "" {
		pc := h.Platforms["claude"]
		pc.Path = f.claudePath
		h.Platforms["claude"] = pc
	}
	if f.cursorPath != "" {
		pc := h.Platforms["cursor"]
		pc.Path = f.cursorPath
		h.Platforms["cursor"] = pc
	}
	if pc, ok := h.Platforms["cursor"]; ok && pc.Enabled && pc.Path == "" && u.ask {
		a, err := u.line("Absolute path of the real Cursor CLI (the cursor-agent on PATH may be another tool)", "")
		if err != nil {
			return err
		}
		pc.Path = a
		h.Platforms["cursor"] = pc
	}
	if f.ackUnprotected != "" {
		seen := map[string]bool{}
		for _, r := range h.Risk.AcknowledgedUnprotected {
			seen[strings.ToLower(r)] = true
		}
		for _, r := range splitList(f.ackUnprotected) {
			if !seen[strings.ToLower(r)] {
				h.Risk.AcknowledgedUnprotected = append(h.Risk.AcknowledgedUnprotected, r)
			}
		}
	}
	if err := h.Validate(); err != nil {
		return usageErr("%v", err)
	}
	return nil
}

// gatherHubConfig applies the flags (and prompts) to the Hub-held settings.
func gatherHubConfig(u *initUI, f initFlags, c *api.ConfigBody) error {
	board := f.board
	if board == "" && c.Board == nil && u.ask {
		a, err := u.line("GitHub Project (owner/number)", "")
		if err != nil {
			return err
		}
		board = a
	}
	if board != "" {
		owner, num, ok := strings.Cut(board, "/")
		n, err := strconv.Atoi(num)
		if !ok || err != nil {
			return usageErr("--board must look like owner/number, for example acme/1")
		}
		if c.Board == nil || c.Board.Owner != owner || c.Board.Project != n {
			c.Board = &api.BoardRef{Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n, Columns: map[string]string{}}
		}
	}
	repos := f.repos
	if repos == "" && len(c.Repos) == 0 && u.ask {
		a, err := u.line("Repos to monitor (owner/name[:stack], comma separated; empty for none yet)", "")
		if err != nil {
			return err
		}
		repos = a
	}
	if repos != "" {
		c.Repos = []api.RepoRef{}
		for _, r := range splitList(repos) {
			name, stack, _ := strings.Cut(r, ":")
			c.Repos = append(c.Repos, api.RepoRef{FullName: name, Stack: stack})
		}
	}
	if f.agents != "" {
		c.EnabledAgents = splitList(f.agents)
	}
	if err := func() error { x := cloneConfig(*c); x.Board = nil; return x.Validate() }(); err != nil {
		return usageErr("%v", err)
	}
	return nil
}

// obtainToken finds the GitHub token: the stored one if it is still wanted,
// otherwise from stdin or a hidden prompt. isNew says it must be saved. The
// token never goes through argv, logs or any output.
func obtainToken(ctx context.Context, u *initUI, f initFlags, p config.Paths, e *Env) (tok secrets.Secret, isNew bool, err error) {
	if !f.replaceToken && !f.tokenStdin {
		t, err := secrets.Read(p.RunnerTokenFile)
		if err == nil {
			return t, false, nil
		}
		if !errors.Is(err, secrets.ErrNotFound) {
			return secrets.Secret{}, false, err
		}
	}
	var raw string
	switch {
	case f.tokenStdin:
		line, rerr := u.in.ReadString('\n')
		if rerr != nil && line == "" {
			return secrets.Secret{}, false, errors.New("--token-stdin: no token on stdin")
		}
		raw = line
	case u.ask && e.ReadPassword != nil:
		raw, err = e.ReadPassword("GitHub token (classic, with the repo and project scopes; input is hidden): ")
		if err != nil {
			return secrets.Secret{}, false, err
		}
		fmt.Fprintln(e.Stdout)
	default:
		return secrets.Secret{}, false, usageErr("no GitHub token is stored; run on a terminal, or pass --token-stdin and send the token on stdin")
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 255 || strings.ContainsAny(raw, " \t\r\n") {
		return secrets.Secret{}, false, errors.New("that does not look like a GitHub token")
	}
	return secrets.New(raw), true, nil
}

// ensureColumns maps every Stage to a Status column, adding the mandatory ones
// that are missing. Existing columns are never changed or removed.
func ensureColumns(ctx context.Context, gh *github.Client, proj github.Project) (map[string]string, []string, error) {
	mapping, missing := github.ResolveColumns(api.MandatoryStages, proj.Columns)
	var created []string
	if len(missing) > 0 {
		if proj.StatusFieldID == "" {
			return nil, nil, errors.New("the Project has no Status field; add a single-select field named Status and run init again")
		}
		if _, err := gh.AddColumns(ctx, proj, missing); err != nil {
			return nil, nil, fmt.Errorf("add Board columns: %w", err)
		}
		created = missing
		again, err := gh.FindProject(ctx, proj.Owner, proj.Number)
		if err != nil {
			return nil, nil, err
		}
		proj = again
		mapping, missing = github.ResolveColumns(api.MandatoryStages, proj.Columns)
		if len(missing) > 0 {
			return nil, nil, fmt.Errorf("the Board still lacks columns for: %s", strings.Join(missing, ", "))
		}
	}
	opt, _ := github.ResolveColumns(api.OptionalStages, proj.Columns)
	for k, v := range opt {
		mapping[k] = v
	}
	return mapping, created, nil
}

func cloneConfig(c api.ConfigBody) api.ConfigBody {
	b, _ := json.Marshal(c)
	var out api.ConfigBody
	_ = json.Unmarshal(b, &out)
	return out
}

// normalise makes nil and empty lists compare equal.
func normalise(c api.ConfigBody) api.ConfigBody {
	c = cloneConfig(c)
	if c.EnabledAgents == nil {
		c.EnabledAgents = []string{}
	}
	if c.Repos == nil {
		c.Repos = []api.RepoRef{}
	}
	return c
}

// saveHost writes the host config only if it differs from what is on disk.
func saveHost(path string, old config.Config, existed bool, nu config.Config) (bool, error) {
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(nu)
	if existed && string(a) == string(b) {
		return false, nil
	}
	if err := config.Save(path, nu); err != nil {
		return false, err
	}
	return true, nil
}
