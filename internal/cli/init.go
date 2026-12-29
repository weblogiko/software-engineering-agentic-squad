package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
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

// initFlags are the answers `squad init` can take without a terminal, for
// scripts. On a terminal the wizard asks instead, and uses a flag only as the
// suggested answer. A flag that is not given keeps whatever is already set up,
// so running init again changes only what the user asks to change.
type initFlags struct {
	nonInteractive bool
	platforms      string
	claudePath     string
	grokPath       string
	board          string
	updateBoard    onceString
	repos          string
	reposSet       bool
	agents         string
	interval       int
	runTimeout     string
	ackUnprotected string
	tokenStdin     bool
	replaceToken   bool
}

// onceString records a flag that may be passed only once, including when the
// value is empty.
type onceString struct {
	value string
	sets  int
}

func (o *onceString) String() string { return o.value }
func (o *onceString) Set(s string) error {
	if o.sets > 0 {
		return errors.New("--update-board may be passed only once")
	}
	o.sets++
	o.value = s
	return nil
}

// initUI reads answers and prints progress.
type initUI struct {
	e *Env
	p Prompter
}

func (u *initUI) say(format string, a ...any) { fmt.Fprintf(u.e.Stdout, format+"\n", a...) }

func (u *initUI) ask(label, def string, validate func(string) error) (string, error) {
	return u.p.Ask(label, def, validate)
}

func (u *initUI) choose(label string, items []Choice, cursor int) (Choice, error) {
	return u.p.Choose(label, items, cursor)
}

// errQuit means the user typed quit at a question. Nothing has been applied by
// then, because the wizard changes nothing before its final confirmation.
var errQuit = errors.New("quit")

// errBack means the user typed back: return to the previous step. Steps are
// safe to run again because each one suggests the answer already given.
var errBack = errors.New("back")

func isBack(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "b", "back":
		return true
	}
	return false
}

// isQuit reports whether an answer asks to stop the wizard.
func isQuit(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "q", "quit", "exit":
		return true
	}
	return false
}

func (u *initUI) line(question, def string) (string, error) {
	return u.ask(question, def, nil)
}

// initState is everything gathered and checked, ready to apply.
type initState struct {
	p             config.Paths
	host          config.Config // as on disk
	hostExists    bool
	newHost       config.Config // as wanted
	store         *hub.Store
	active        api.ConfigResponse
	want          api.ConfigBody
	token         secrets.Secret
	tokenIsNew    bool
	gh            *github.Client
	proj          github.Project
	touchBoard    bool
	columnIndex   int
	namedOwner    string
	namedProject  int
	boardMode     string
	attachment    []api.RepoRef
	attachmentSet bool
	warnEmptyNew  bool
}

// runInit is `squad init`: it sets up this machine, and is safe to run again.
// On a terminal it is a wizard. It checks everything first, makes only the
// changes that are missing, and installs the schedule last, so a machine that
// fails a check never starts running Sweeps.
func runInit(ctx context.Context, e *Env, args []string) error {
	var f initFlags
	fs := newFlagSet("init", e)
	fs.BoolVar(&f.nonInteractive, "non-interactive", false, "never prompt; take every answer from flags and stdin (for scripts)")
	fs.StringVar(&f.platforms, "platforms", "", "the one AI platform to use: claude or grok")
	fs.StringVar(&f.claudePath, "claude-path", "", "absolute path of the claude CLI (default: look it up on PATH)")
	fs.StringVar(&f.grokPath, "grok-path", "", "absolute path of the Grok launcher, the agent command")
	fs.StringVar(&f.board, "board", "", "GitHub Project as owner/number, for example acme/1")
	fs.Var(&f.updateBoard, "update-board", "add or update one Board as owner/number, leaving any others in place")
	fs.StringVar(&f.repos, "repos", "", "monitored repos, comma separated owner/name[:stack]")
	fs.StringVar(&f.agents, "agents", "", "Agents to enable, comma separated (empty keeps the current list)")
	fs.IntVar(&f.interval, "interval", 0, "minutes between Sweeps (default 30, minimum 2)")
	fs.StringVar(&f.runTimeout, "run-timeout", "", "how long one agent may run (default 6h; 90m, 1h30m, or whole minutes)")
	fs.StringVar(&f.ackUnprotected, "ack-unprotected", "", "repos whose branch protection cannot be verified but you accept anyway")
	fs.BoolVar(&f.tokenStdin, "token-stdin", false, "read the GitHub token from the first line of stdin")
	fs.BoolVar(&f.replaceToken, "replace-token", false, "ask for a new GitHub token even if one is stored")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErr("takes no arguments")
	}
	if f.runTimeout != "" {
		if _, err := config.ParseRunTimeout(f.runTimeout); err != nil {
			return usageErr("--run-timeout: %v", err)
		}
	}
	fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "repos" {
			f.reposSet = true
		}
	})
	if f.board != "" && f.updateBoard.value != "" {
		return usageErr("--update-board cannot be combined with --board")
	}
	p, err := e.Paths()
	if err != nil {
		return err
	}
	if err := p.CheckSeparation(); err != nil {
		return err
	}
	u := &initUI{e: e, p: e.prompter()}
	wizard := !f.nonInteractive && !f.tokenStdin && e.IsTerminal != nil && e.IsTerminal()
	if !wizard && !f.nonInteractive && !f.tokenStdin {
		return usageErr("squad init is a guided setup and needs a terminal. To run it from a script, use --non-interactive with the flags (see --help) and --token-stdin")
	}

	st := &initState{p: p, columnIndex: -1}
	st.host, st.hostExists, err = config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	st.newHost = st.host
	st.newHost.Platforms = map[string]config.PlatformConfig{}
	for k, v := range st.host.Platforms {
		st.newHost.Platforms[k] = v
	}
	st.newHost.Risk.AcknowledgedUnprotected = append([]string{}, st.host.Risk.AcknowledgedUnprotected...)

	for _, d := range []string{p.Root, p.SecretsDir, p.DataDir, p.RunDir, p.LogsDir} {
		if err := secrets.EnsureDir(d); err != nil {
			return err
		}
	}
	st.store, err = hub.Open(p.HubDB)
	if err != nil {
		return err
	}
	defer st.store.Close()
	if st.active, err = st.store.ActiveConfig(); err != nil {
		return err
	}
	st.want = cloneConfig(st.active.Body)

	if wizard {
		ok, err := runWizard(ctx, e, u, f, st)
		if errors.Is(err, errQuit) {
			u.say("")
			u.say("Okay, stopped. Nothing was changed. Run `squad init` again whenever you're ready.")
			return nil
		}
		if err != nil || !ok {
			return err
		}
	} else if err := checkFromFlags(ctx, e, u, f, st); err != nil {
		return err
	}
	return applyInit(ctx, e, u, st)
}

// ---- shared helpers ----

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

func isKnownPlatform(n string) bool {
	for _, k := range config.KnownPlatforms {
		if k == n {
			return true
		}
	}
	return false
}

// grokMachine is the OS and home used to find the Grok launcher.
func grokMachine(e *Env) platform.Host {
	goos := e.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	home := ""
	if e.UserHome != nil {
		home, _ = e.UserHome()
	}
	return platform.Host{GOOS: goos, Home: home}
}

func grokRun(e *Env) (platform.Exec, []string) {
	run := e.Exec
	if run == nil {
		run = platform.OSExec(os.TempDir())
	}
	return run, runenv.Scrubbed(e.Getenv, runenv.Options{})
}

func discoverGrok(ctx context.Context, e *Env) string {
	run, env := grokRun(e)
	return platform.DiscoverGrok(ctx, run, grokMachine(e), env)
}

func resolveGrokPath(ctx context.Context, e *Env, raw string) (string, error) {
	run, env := grokRun(e)
	return platform.ResolveUserGrokPath(ctx, run, raw, grokMachine(e), env)
}

// platformChecks runs the free login checks for one platform, with a scrubbed
// environment.
func platformChecks(ctx context.Context, e *Env, name string, pc config.PlatformConfig) []api.Check {
	env := runenv.Scrubbed(e.Getenv, runenv.Options{})
	run, lookPath := e.Exec, e.LookPath
	if run == nil {
		run = platform.OSExec(os.TempDir())
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	switch name {
	case "claude":
		return platform.Claude(ctx, run, lookPath, pc.Path, env)
	case "grok":
		return platform.Grok(ctx, run, pc.Path, env)
	}
	return nil
}

// checkToken says whether the GitHub token is accepted and has what it needs.
func checkToken(ctx context.Context, gh *github.Client) (github.Viewer, error) {
	viewer, err := gh.Viewer(ctx)
	if err != nil {
		return viewer, fmt.Errorf("the GitHub token was not accepted: %w", err)
	}
	switch {
	case !viewer.HasScopeHeader:
		return viewer, errors.New("fine-grained tokens are not supported in M1; create a classic token with the repo and project scopes")
	case !viewer.HasScope("repo") || !viewer.HasScope("project"):
		return viewer, fmt.Errorf("the token needs the repo and project scopes; it has: %s", strings.Join(viewer.Scopes, ", "))
	}
	return viewer, nil
}

func parseBoard(s string) (owner string, n int, err error) {
	o, num, ok := strings.Cut(strings.TrimSpace(s), "/")
	n, cerr := strconv.Atoi(num)
	if !ok || cerr != nil || o == "" || n < 1 {
		return "", 0, errors.New("a Project looks like owner/number, for example acme/1")
	}
	return o, n, nil
}

func parseRepos(s string) []api.RepoRef {
	repos := []api.RepoRef{}
	for _, r := range splitList(s) {
		name, stack, _ := strings.Cut(r, ":")
		repos = append(repos, api.RepoRef{FullName: name, Stack: stack})
	}
	return repos
}

// ---- the non-interactive path ----

// checkFromFlags takes every answer from flags, checks everything and fails on
// the first problem. Nothing is changed.
func checkFromFlags(ctx context.Context, e *Env, u *initUI, f initFlags, st *initState) error {
	h := &st.newHost
	if f.interval != 0 {
		h.Schedule.IntervalMinutes = f.interval
	}
	if f.runTimeout != "" {
		n, err := config.ParseRunTimeout(f.runTimeout)
		if err != nil {
			return usageErr("--run-timeout: %v", err)
		}
		h.RunTimeoutMinutes = n
	}
	if f.platforms != "" {
		names := splitList(f.platforms)
		if len(names) != 1 || !isKnownPlatform(names[0]) {
			return usageErr("pick one AI platform: --platforms claude or --platforms grok")
		}
		for k := range h.Platforms {
			pc := h.Platforms[k]
			pc.Enabled = false
			h.Platforms[k] = pc
		}
		pc := h.Platforms[names[0]]
		pc.Enabled = true
		h.Platforms[names[0]] = pc
	}
	if f.claudePath != "" {
		pc := h.Platforms["claude"]
		pc.Path = f.claudePath
		h.Platforms["claude"] = pc
	}
	if f.grokPath != "" {
		resolved, err := resolveGrokPath(ctx, e, f.grokPath)
		if err != nil {
			return usageErr("--grok-path: %v", err)
		}
		pc := h.Platforms["grok"]
		pc.Path = resolved
		h.Platforms["grok"] = pc
	}
	if pc, ok := h.Platforms["grok"]; ok && pc.Enabled && pc.Path == "" {
		if found := discoverGrok(ctx, e); found != "" {
			pc.Path = found
			h.Platforms["grok"] = pc
		}
	}
	if f.ackUnprotected != "" {
		for _, r := range splitList(f.ackUnprotected) {
			if !h.IsAcknowledged(r) {
				h.Risk.AcknowledgedUnprotected = append(h.Risk.AcknowledgedUnprotected, r)
			}
		}
	}
	if err := h.Validate(); err != nil {
		return usageErr("%v", err)
	}

	body, plan, err := planFromFlags(st.active.Body, f)
	if err != nil {
		var use flagUseError
		if errors.As(err, &use) {
			return usageErr("%s", use.msg)
		}
		return err
	}
	st.want = body
	st.touchBoard = plan.touch
	st.columnIndex = plan.columnIndex
	st.namedOwner = plan.owner
	st.namedProject = plan.project
	st.boardMode = plan.mode
	st.warnEmptyNew = plan.warnEmptyNew
	if err := st.want.ValidateReady(); err != nil {
		return usageErr("%v", err)
	}

	u.say("Checking this machine:")
	var problems []string
	report := func(c api.Check) {
		u.say("  [%s] %s%s", strings.ToUpper(c.Status), c.Name, detail(c.Detail))
		if c.Status == api.CheckFail {
			problems = append(problems, c.Name)
		}
	}
	enabled := 0
	for _, name := range config.KnownPlatforms {
		if pc, ok := h.Platforms[name]; ok && pc.Enabled {
			enabled++
			for _, c := range platformChecks(ctx, e, name, pc) {
				report(c)
			}
		}
	}
	switch enabled {
	case 0:
		return usageErr("enable one AI platform: --platforms claude or --platforms grok")
	case 1:
	default:
		return usageErr("the host config enables %s; pass --platforms with the one the Squad should use", strings.Join(h.EnabledPlatforms(), ", "))
	}

	if !f.replaceToken && !f.tokenStdin {
		t, err := secrets.Read(st.p.RunnerTokenFile)
		switch {
		case err == nil:
			st.token = t
		case !errors.Is(err, secrets.ErrNotFound):
			return err
		}
	}
	if st.token.Reveal() == "" {
		if !f.tokenStdin {
			return usageErr("no GitHub token is stored; pass --token-stdin and send the token on stdin")
		}
		line, rerr := bufio.NewReader(e.Stdin).ReadString('\n')
		if rerr != nil && line == "" {
			return errors.New("--token-stdin: no token on stdin")
		}
		raw := strings.TrimSpace(line)
		if !plausibleToken(raw) {
			return errors.New("that does not look like a GitHub token")
		}
		st.token, st.tokenIsNew = secrets.New(raw), true
	}
	st.gh = github.New(st.token, e.GitHubBase, nil)
	viewer, err := checkToken(ctx, st.gh)
	if err != nil {
		return err
	}
	u.say("  [OK] github: token: valid for %s; scopes repo and project", oneLineText(viewer.Login))

	if st.touchBoard {
		st.proj, err = st.gh.FindProject(ctx, st.namedOwner, st.namedProject)
		if err != nil {
			return fmt.Errorf("cannot read the Board (%s project %d): %w", st.namedOwner, st.namedProject, err)
		}
		u.say("  [OK] board: project: %s project %d is readable", oneLineText(st.proj.Owner), st.proj.Number)
	}

	for _, r := range st.want.Repos {
		report(runner.CheckRepo(ctx, st.gh, st.newHost, r.FullName))
	}
	if len(st.want.Repos) == 0 || st.warnEmptyNew {
		u.say("  [WARN] repos: none are monitored yet; add some with --repos")
	}
	if len(problems) > 0 {
		return fmt.Errorf("%d check(s) failed, so nothing was installed: %s", len(problems), strings.Join(problems, "; "))
	}
	return nil
}

func plausibleToken(raw string) bool {
	return raw != "" && len(raw) <= 255 && !strings.ContainsAny(raw, " \t\r\n")
}

// ---- applying ----

// configStillCurrent refuses to apply when the active version is no longer the
// one this run read. The token and the Board have not been changed yet.
func configStillCurrent(st *initState) error {
	cur, err := st.store.ActiveConfig()
	if err != nil {
		return err
	}
	if cur.Version != st.active.Version {
		return errors.New("the config changed; run squad init again")
	}
	return nil
}

// applyInit makes every change that is still missing, then installs the
// schedule last.
func applyInit(ctx context.Context, e *Env, u *initUI, st *initState) error {
	if err := configStillCurrent(st); err != nil {
		return err
	}
	p := st.p
	u.say("Setting up:")
	if st.tokenIsNew {
		if err := secrets.Write(p.RunnerTokenFile, st.token); err != nil {
			return fmt.Errorf("save the GitHub token: %w", err)
		}
		u.say("  [done] GitHub token saved to %s (mode 0600; never shown, never sent to an AI)", p.RunnerTokenFile)
	} else {
		u.say("  [unchanged] GitHub token")
	}

	if st.touchBoard {
		cols, created, err := ensureColumns(ctx, st.gh, st.proj)
		if err != nil {
			return err
		}
		if st.columnIndex >= 0 && st.columnIndex < len(st.want.Boards) {
			label := fmt.Sprintf("%s/%d", st.want.Boards[st.columnIndex].Owner, st.want.Boards[st.columnIndex].Project)
			if len(created) > 0 {
				u.say("  [done] Board %s: added column(s) %s (existing cards keep their status)", label, strings.Join(created, ", "))
			} else {
				u.say("  [unchanged] Board %s columns", label)
			}
			st.want.Boards[st.columnIndex].Columns = cols
		} else if st.want.Board != nil {
			if len(created) > 0 {
				u.say("  [done] Board: added column(s) %s (existing cards keep their status)", strings.Join(created, ", "))
			} else {
				u.say("  [unchanged] Board columns")
			}
			st.want.Board.Columns = cols
		}
	}

	if err := st.want.Validate(); err != nil {
		return fmt.Errorf("the resulting Hub configuration is invalid: %w", err)
	}
	if !reflect.DeepEqual(normalise(st.want), normalise(st.active.Body)) {
		v, err := st.store.AddConfigVersionFrom(st.want, "host", "squad init", st.active.Version)
		if errors.Is(err, hub.ErrConfigChanged) {
			return errors.New("the config changed; run squad init again")
		}
		if err != nil {
			return err
		}
		u.say("  [done] Hub configuration: new version %d", v)
	} else {
		u.say("  [unchanged] Hub configuration (version %d)", st.active.Version)
	}

	if _, err := hub.EnsureRunnerSecret(p.HubRunnerSecretFile); err != nil {
		return err
	}
	if changed, err := saveHost(p.ConfigFile, st.host, st.hostExists, st.newHost); err != nil {
		return err
	} else if changed {
		u.say("  [done] Host configuration: %s", p.ConfigFile)
	} else {
		u.say("  [unchanged] Host configuration")
	}

	// The schedule goes in last.
	var exe string
	var err error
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
		Exe: exe, SquadHome: p.Root, LogsDir: p.LogsDir, IntervalMinutes: st.newHost.Schedule.IntervalMinutes,
		Home: home, UID: uid, GOOS: goos,
	}, cmd)
	if err != nil {
		return fmt.Errorf("install the schedule: %w", err)
	}
	state := "done"
	if !res.Changed {
		state = "unchanged"
	}
	u.say("  [%s] Schedule (%s): a Sweep every %d minutes", state, res.Method, st.newHost.Schedule.IntervalMinutes)
	u.say("")
	u.say("All set. Next steps:")
	u.say("  1. squad user add <name>   create your login for the Hub")
	u.say("  2. squad hub serve         start the Hub (it prints the address to open)")
	u.say("The schedule will now run `squad sweep` every %d minutes.", st.newHost.Schedule.IntervalMinutes)
	return nil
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
	if c.Boards == nil {
		c.Boards = []api.BoardEntry{}
	}
	for i := range c.Boards {
		if c.Boards[i].Repos == nil {
			c.Boards[i].Repos = []string{}
		}
		if c.Boards[i].Columns == nil {
			c.Boards[i].Columns = map[string]string{}
		}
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
