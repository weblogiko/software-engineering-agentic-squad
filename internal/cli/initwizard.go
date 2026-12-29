package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// Stacks the Squad has agents for (see README).
var stacks = []string{"go", "python", "javascript", "rust", "java", "cpp", "csharp", "opentofu"}

const wizardSteps = 8

func (u *initUI) step(n int, title string) {
	u.say("")
	u.say("── Step %d of %d: %s ──", n, wizardSteps, title)
	u.say("(on a list, b goes back and q quits; on a typed question, type back or quit)")
	u.say("")
}

func (u *initUI) yesNo(question string, def bool) (bool, error) {
	id := "no"
	if def {
		id = "yes"
	}
	items := yesNoItems()
	got, err := u.choose(question, items, cursorFor(items, id))
	if err != nil {
		return false, err
	}
	return got.ID == "yes", nil
}

// runWizard walks the user through every question, checking each answer as it
// is given. Nothing is changed on this machine or on GitHub until the final
// confirmation. It returns false if the user declined to apply.
func runWizard(ctx context.Context, e *Env, u *initUI, f initFlags, st *initState) (bool, error) {
	var applied bool
	visited := make([]bool, wizardSteps)
	u.say("Welcome to the Software Engineering Agentic Squad setup.")
	u.say("")
	u.say("I'll ask you %d things, one at a time. For each I'll explain what I need and", wizardSteps)
	u.say("check your answer straight away, so a typo shows up now and not at 3am.")
	u.say("")
	u.say("Some promises:")
	u.say("  - Nothing is changed on this machine or on GitHub until you confirm at the end.")
	u.say("  - Nothing is ever deleted, and the schedule that runs the Squad is installed last.")
	u.say("  - You can run `squad init` again whenever you like; it changes only what differs.")
	u.say("  - Press Enter to accept the suggested answer.")
	u.say("  - On a list, press b to go back or q to quit. On a typed question, type back or quit.")
	u.say("  - Ctrl-C also stops. Nothing is changed if you quit.")

	steps := []func(f initFlags) error{
		func(f initFlags) error { return wizPlatforms(ctx, e, u, f, st) },
		func(f initFlags) error { return wizToken(ctx, e, u, f, st) },
		func(f initFlags) error { return wizBoard(ctx, u, f, st) },
		func(f initFlags) error { return wizRepos(ctx, u, f, st) },
		func(f initFlags) error { return wizAgents(u, f, st) },
		func(f initFlags) error { return wizInterval(u, f, st) },
		func(f initFlags) error { return wizRunTimeout(u, f, st) },
		func(initFlags) error {
			ok, err := wizConfirm(u, st)
			applied = ok
			return err
		},
	}
	for i := 0; i < len(steps); {
		fl := f
		if visited[i] {
			// Flags only suggest the first answer; on a revisit keep what the user chose.
			fl = revisitFlags(f)
		}
		visited[i] = true
		err := steps[i](fl)
		switch {
		case err == nil:
			i++
		case errors.Is(err, errBack):
			if i == 0 {
				u.say("")
				u.say("This is the first question, so there is nothing to go back to.")
			} else {
				i--
			}
		default:
			return false, err
		}
	}
	return applied, nil
}

// revisitFlags drops the flags that only suggest an answer, so going back to a
// step shows the answer the user gave, not the original flag.
func revisitFlags(f initFlags) initFlags {
	f.platforms, f.claudePath, f.grokPath = "", "", ""
	f.board, f.repos, f.agents, f.interval, f.runTimeout = "", "", "", 0, ""
	f.updateBoard.value = ""
	f.replaceToken = false
	return f
}

// ---- 1. AI platforms ----

func wizPlatforms(ctx context.Context, e *Env, u *initUI, f initFlags, st *initState) error {
	h := &st.newHost
	u.step(1, "Your AI tools")
	u.say("The Squad does its work by driving an AI command-line tool that is already")
	u.say("installed and logged in on this machine.")
	u.say("")
	u.say("Available providers: %s", strings.Join(config.KnownPlatforms, ", "))
	u.say("")
	u.say("  claude  Claude Code. Log in first with:  claude auth login")
	u.say("  grok    Grok Build, the `agent` command. I'll use the launcher on this")
	u.say("          machine, and ask where it is only if it is not there.")
	u.say("")
	u.say("Name one. A Sweep launches that tool, and only that tool.")
	u.say("I'll check it is installed and logged in; this costs nothing.")
	u.say("To use the other one later, run: squad config platform <name>")
	def := f.platforms
	if def == "" {
		on := h.EnabledPlatforms()
		if len(on) == 1 {
			def = on[0]
		}
	}
	items := make([]Choice, 0, len(config.KnownPlatforms))
	for _, name := range config.KnownPlatforms {
		items = append(items, Choice{ID: name, Label: name})
	}
	for {
		got, err := u.choose("Which AI tool should the Squad use?", items, cursorFor(items, def))
		if err != nil {
			return err
		}
		for k := range h.Platforms {
			pc := h.Platforms[k]
			pc.Enabled = false
			h.Platforms[k] = pc
		}
		ok, err := wizOnePlatform(ctx, e, u, f, st, got.ID)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		u.say("")
		u.say("No AI tool is ready yet. The Squad needs one. Let's try again.")
	}
}

// wizOnePlatform checks one platform, helping the user fix problems. It
// returns false if the user chose to leave it out.
func wizOnePlatform(ctx context.Context, e *Env, u *initUI, f initFlags, st *initState, name string) (bool, error) {
	h := &st.newHost
	pc := h.Platforms[name]
	pc.Enabled = true
	switch {
	case name == "claude" && f.claudePath != "":
		pc.Path = f.claudePath
	case name == "grok" && f.grokPath != "":
		pc.Path = f.grokPath
	}
	var machine platform.Host
	var run platform.Exec
	var env []string
	var askGrokPath func() error
	if name == "grok" {
		machine = grokMachine(e)
		run, env = grokRun(e)
		askGrokPath = func() error {
			u.say("")
			u.say("I couldn't find the Grok launcher (`agent`) on this machine.")
			u.say("On %s it is usually", machine.OSName())
			u.say("  %s", machine.GrokInstallHint())
			u.say("Give the full path of that command.")
			for {
				p, err := u.line("Full path of the agent command", pc.Path)
				if err != nil {
					return err
				}
				if p == "" {
					u.say("I need a full path. Type back or quit to leave this step.")
					continue
				}
				resolved, err := platform.ResolveUserGrokPath(ctx, run, p, machine, env)
				if err != nil {
					u.say("%s.", err.Error())
					continue
				}
				pc.Path = resolved
				return nil
			}
		}
		if pc.Path != "" {
			if resolved, err := platform.ResolveUserGrokPath(ctx, run, pc.Path, machine, env); err == nil {
				pc.Path = resolved
			}
		} else if found := platform.DiscoverGrok(ctx, run, machine, env); found != "" {
			pc.Path = found
		} else if err := askGrokPath(); err != nil {
			return false, err
		}
	}
	for {
		h.Platforms[name] = pc
		u.say("")
		u.say("Checking %s:", name)
		failed := false
		for _, c := range platformChecks(ctx, e, name, pc) {
			u.say("  [%s] %s%s", strings.ToUpper(c.Status), c.Name, detail(c.Detail))
			failed = failed || c.Status == api.CheckFail
		}
		if !failed {
			return true, nil
		}
		u.say("")
		u.say("%s isn't ready. Fix the problem above in another window, then retry the check.", name)
		items := []Choice{
			{ID: "retry", Label: "Retry the check"},
			{ID: "skip", Label: "Skip this tool"},
		}
		if name == "grok" {
			items = []Choice{
				{ID: "retry", Label: "Retry the check"},
				{ID: "path", Label: "Enter a path"},
				{ID: "skip", Label: "Skip this tool"},
			}
		}
		got, err := u.choose("What should I do?", items, 0)
		if err != nil {
			return false, err
		}
		switch got.ID {
		case "skip":
			pc.Enabled = false
			h.Platforms[name] = pc
			return false, nil
		case "path":
			if err := askGrokPath(); err != nil {
				return false, err
			}
		}
	}
}

// ---- 2. GitHub token ----

func wizToken(ctx context.Context, e *Env, u *initUI, f initFlags, st *initState) error {
	u.step(2, "Your GitHub token")
	if st.tokenIsNew && !st.token.Empty() {
		u.say("You already gave me a working token in this session.")
		keep, err := u.yesNo("Keep using it?", true)
		if err != nil {
			return err
		}
		if keep {
			return nil
		}
		st.token, st.tokenIsNew, st.gh = secrets.Secret{}, false, nil
	}
	stored, err := secrets.Read(st.p.RunnerTokenFile)
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return err
	}
	if err == nil && !f.replaceToken {
		gh := github.New(stored, e.GitHubBase, nil)
		if viewer, cerr := checkToken(ctx, gh); cerr == nil {
			u.say("I already have a GitHub token stored for %s, and it still works.", oneLineText(viewer.Login))
			keep, err := u.yesNo("Keep using it?", true)
			if err != nil {
				return err
			}
			if keep {
				st.token, st.gh = stored, gh
				return nil
			}
		} else {
			u.say("The token I have stored no longer works: %v", cerr)
			u.say("Let's replace it.")
			u.say("")
		}
	}
	u.say("The Squad needs a GitHub token to read your Project board and repositories, and")
	u.say("to open pull requests. It must be a *classic* personal access token.")
	u.say("")
	u.say("To create one:")
	u.say("  1. Open https://github.com/settings/tokens/new")
	u.say("  2. Give it a name such as \"agentic squad\" and an expiry you are comfortable with.")
	u.say("  3. Tick two scopes: `repo` and `project`. Nothing else is needed.")
	u.say("  4. Click \"Generate token\" and copy it (it starts with ghp_).")
	u.say("")
	u.say("What happens to it: I check it now, then store it in a file only you can read")
	u.say("(%s). It is never shown, never written to a log,", st.p.RunnerTokenFile)
	u.say("never passed on a command line, and never given to an AI tool.")
	u.say("Your typing is hidden, so paste it and press Enter.")
	const attempts = 3
	for i := 1; i <= attempts; i++ {
		u.say("")
		raw, err := u.p.Secret("GitHub token (input is hidden) " + promptNavHint)
		if err != nil {
			return mapPromptErr(err)
		}
		raw = strings.TrimSpace(raw)
		if isQuit(raw) {
			return errQuit
		}
		if isBack(raw) {
			return errBack
		}
		if !plausibleToken(raw) {
			u.say("That doesn't look like a token (it should be one string, with no spaces). Type back or quit to leave.")
			continue
		}
		gh := github.New(secrets.New(raw), e.GitHubBase, nil)
		viewer, err := checkToken(ctx, gh)
		if err != nil {
			u.say("That token didn't work: %v", err)
			if i < attempts {
				u.say("Try again; you can create a new one at the link above.")
			}
			continue
		}
		u.say("Thanks. GitHub accepted it: you are %s, and it has the repo and project scopes.", oneLineText(viewer.Login))
		st.token, st.tokenIsNew, st.gh = secrets.New(raw), true, gh
		return nil
	}
	return errors.New("no working GitHub token after 3 tries; nothing was changed. Run `squad init` again when you have one")
}

// ---- 3. Board ----

func wizBoard(ctx context.Context, u *initUI, f initFlags, st *initState) error {
	u.step(3, "Your Project board")
	u.say("The Squad tracks work on a GitHub Project (the new \"Projects\" boards, not")
	u.say("classic ones). Cards move through columns: To Do, Refining, Ready, In Progress,")
	u.say("In Review, Needs Human and Done. I'll add any of those that are missing and leave")
	u.say("everything else alone; your existing cards keep their column.")
	u.say("")
	u.say("Give the Project as owner/number. You can read both off its URL:")
	u.say("  https://github.com/orgs/acme/projects/3   ->  acme/3")
	u.say("  https://github.com/users/jane/projects/1  ->  jane/1")
	u.say("Don't have one yet? Create it at https://github.com/new/project (a Board layout), then come back.")
	stored := storedBoards(st.active.Body)
	if len(stored) > 0 {
		var labels []string
		for _, b := range stored {
			labels = append(labels, fmt.Sprintf("%s/%d", b.owner, b.project))
		}
		u.say("Boards already set up: %s.", strings.Join(labels, ", "))
		u.say("Name the Project this run adds or updates. Press Enter to take the first one.")
	}
	def := f.board
	if def == "" {
		def = f.updateBoard.value
	}
	if def == "" && st.namedOwner != "" {
		def = fmt.Sprintf("%s/%d", st.namedOwner, st.namedProject)
	}
	if def == "" && st.want.Board != nil && len(st.want.Boards) == 0 {
		def = fmt.Sprintf("%s/%d", st.want.Board.Owner, st.want.Board.Project)
	}
	if def == "" && len(stored) > 0 {
		def = fmt.Sprintf("%s/%d", stored[0].owner, stored[0].project)
	}
	for {
		ans, err := u.line("Which Project?", def)
		if err != nil {
			return err
		}
		owner, n, err := parseBoard(ans)
		if err != nil {
			u.say("That doesn't look right: %v.", err)
			continue
		}
		proj, err := st.gh.FindProject(ctx, owner, n)
		if err != nil {
			u.say("I couldn't open %s/%d: %v", owner, n, err)
			u.say("Check the owner and number, and that your token can see that Project.")
			continue
		}
		mode := "single"
		explicit := st.active.Body.Board == nil && len(st.active.Body.Boards) > 0
		sameStored := len(stored) == 1 && strings.EqualFold(stored[0].owner, owner) && stored[0].project == n
		switch {
		case explicit:
			mode = "update"
		case len(stored) == 1 && !sameStored:
			keep, err := u.yesNo(fmt.Sprintf("Keep %s/%d and add this Project as another Board?", stored[0].owner, stored[0].project), false)
			if err != nil {
				return err
			}
			if keep {
				mode = "add"
			}
		}
		if fmt.Sprintf("%s/%d", st.namedOwner, st.namedProject) != fmt.Sprintf("%s/%d", owner, n) || st.boardMode != mode {
			st.attachment, st.attachmentSet = nil, false
		}
		st.boardMode = mode
		st.touchBoard = true
		st.proj = proj
		st.columnIndex = -1
		if mode == "single" {
			if len(st.want.Boards) > 0 {
				st.want.Repos = append([]api.RepoRef{}, st.active.Body.Repos...)
				st.want.Boards = nil
			}
			keep := st.want.Board != nil && strings.EqualFold(st.want.Board.Owner, owner) && st.want.Board.Project == n
			if !keep {
				st.want.Board = &api.BoardRef{Kind: api.BoardKindGitHubProjects, Owner: owner, Project: n, Columns: map[string]string{}}
				st.namedOwner, st.namedProject = owner, n
			} else {
				st.namedOwner, st.namedProject = st.want.Board.Owner, st.want.Board.Project
			}
		} else {
			st.namedOwner, st.namedProject = owner, n
		}
		names := make([]string, 0, len(proj.Columns))
		for _, c := range proj.Columns {
			names = append(names, c.Name)
		}
		u.say("Found it: %q, with these columns: %s.", oneLineText(proj.Title), strings.Join(names, ", "))
		_, missing := github.ResolveColumns(api.MandatoryStages, proj.Columns)
		if len(missing) > 0 {
			if proj.StatusFieldID == "" {
				u.say("This Project has no Status field, so it can't have columns. Add a single-select field named Status, or pick another Project.")
				continue
			}
			u.say("I will add these columns when you confirm at the end: %s.", strings.Join(missing, ", "))
		} else {
			u.say("It already has every column the Squad needs.")
		}
		return nil
	}
}

// storedBoard is one Board already in the active config, for the wizard to show.
type storedBoard struct {
	owner   string
	project int
	repos   []string
}

func storedBoards(c api.ConfigBody) []storedBoard {
	if c.Board == nil && len(c.Boards) > 0 {
		var out []storedBoard
		for _, b := range c.Boards {
			out = append(out, storedBoard{owner: b.Owner, project: b.Project, repos: append([]string{}, b.Repos...)})
		}
		return out
	}
	if c.Board != nil {
		return []storedBoard{{owner: c.Board.Owner, project: c.Board.Project, repos: repoNames(c.Repos)}}
	}
	return nil
}

// ---- 4. Repos ----

func wizRepos(ctx context.Context, u *initUI, f initFlags, st *initState) error {
	if st.boardMode == "add" || st.boardMode == "update" {
		return wizAttachedRepos(ctx, u, f, st)
	}
	u.step(4, "Repositories to watch")
	u.say("Which GitHub repositories should the Squad work on? Give them as owner/name.")
	u.say("")
	u.say("For each repo I check that your token can push to it and that its default branch")
	u.say("is protected, because the Squad may open pull requests but must never be able to")
	u.say("merge them: that is always your job. Protection should require resolved")
	u.say("conversations before merging (Settings > Branches).")
	u.say("")
	var keep []api.RepoRef
	if f.repos != "" {
		keep = parseRepos(f.repos)
	} else {
		keep = st.want.Repos
	}
	st.want.Repos = []api.RepoRef{}
	if len(keep) > 0 {
		var names []string
		for _, r := range keep {
			names = append(names, r.FullName)
		}
		u.say("Currently: %s", strings.Join(names, ", "))
		ok, err := u.yesNo("Keep these (they will be checked again)?", true)
		if err != nil {
			return err
		}
		if ok {
			for _, r := range keep {
				if c := runner.CheckRepo(ctx, st.gh, st.newHost, r.FullName); c.Status == api.CheckOK {
					u.say("  [OK] %s%s", r.FullName, detail(c.Detail))
					st.want.Repos = append(st.want.Repos, r)
				} else if added, err := wizRepoProblem(ctx, u, st, r.FullName, c); err != nil {
					return err
				} else if added {
					st.want.Repos = append(st.want.Repos, r)
				}
			}
		}
	}
	u.say("")
	u.say("Add each repository as owner/name. One is enough.")
	u.say("Press Enter to accept [continue] and go on. You can add more later by running `squad init` again.")
	for {
		name, err := u.line("Repository (owner/name)", "continue")
		if err != nil {
			return err
		}
		if name == "" || strings.EqualFold(name, "continue") {
			break
		}
		if !validRepoName(name) {
			u.say("A repository looks like owner/name, for example acme/api.")
			continue
		}
		if repoListed(st.want.Repos, name) {
			u.say("%s is already in the list.", name)
			continue
		}
		c := runner.CheckRepo(ctx, st.gh, st.newHost, name)
		if c.Status != api.CheckOK {
			added, err := wizRepoProblem(ctx, u, st, name, c)
			if err != nil {
				return err
			}
			if !added {
				continue
			}
		} else {
			u.say("  [OK] %s%s", name, detail(c.Detail))
		}
		stack, err := wizStack(u, name)
		if err != nil {
			return err
		}
		st.want.Repos = append(st.want.Repos, api.RepoRef{FullName: name, Stack: stack})
	}
	if len(st.want.Repos) == 0 {
		u.say("No repositories yet. The Squad will have nothing to work on until you add one.")
	}
	return nil
}

// wizAttachedRepos asks for the repos of the one Board this run adds or updates.
// Other Boards are shown and left alone. The squad-wide list becomes the union.
func wizAttachedRepos(ctx context.Context, u *initUI, f initFlags, st *initState) error {
	u.step(4, "Repositories to watch")
	u.say("Which repositories should this Board work on? Give them as owner/name.")
	u.say("A repository can be on more than one Board. Its language is stored once, for the whole squad.")
	u.say("")
	u.say("For each repo I check that your token can push to it and that its default branch")
	u.say("is protected, because the Squad may open pull requests but must never be able to")
	u.say("merge them: that is always your job. Protection should require resolved")
	u.say("conversations before merging (Settings > Branches).")
	u.say("")
	for _, b := range storedBoards(st.active.Body) {
		if st.boardMode == "update" && strings.EqualFold(b.owner, st.namedOwner) && b.project == st.namedProject {
			continue
		}
		label := "(none)"
		if len(b.repos) > 0 {
			label = strings.Join(b.repos, ", ")
		}
		u.say("  %s/%d: %s (unchanged)", b.owner, b.project, label)
	}
	var keep []api.RepoRef
	switch {
	case f.repos != "":
		keep = parseRepos(f.repos)
	case st.attachmentSet:
		keep = st.attachment
	case st.boardMode == "update":
		keep = reposOf(st.active.Body.Repos, reposOn(st.active.Body, st.namedOwner, st.namedProject))
	}
	chosen := []api.RepoRef{}
	if len(keep) > 0 {
		var names []string
		for _, r := range keep {
			names = append(names, r.FullName)
		}
		u.say("Currently on this Board: %s", strings.Join(names, ", "))
		ok, err := u.yesNo("Keep these (they will be checked again)?", true)
		if err != nil {
			return err
		}
		if ok {
			for _, r := range keep {
				added, stack, err := acceptRepo(ctx, u, st, r.FullName, r.Stack, true)
				if err != nil {
					return err
				}
				if added {
					chosen = append(chosen, api.RepoRef{FullName: storedRepoName(st, r.FullName), Stack: stack})
				}
			}
		}
	}
	u.say("")
	u.say("Add each repository as owner/name. Press Enter to accept [continue] and go on.")
	if err := u.finishAttachment(ctx, st, chosen); err != nil {
		return err
	}
	for {
		name, err := u.line("Repository (owner/name)", "continue")
		if err != nil {
			return err
		}
		if name == "" || strings.EqualFold(name, "continue") {
			break
		}
		if !validRepoName(name) {
			u.say("A repository looks like owner/name, for example acme/api.")
			continue
		}
		if repoListed(chosen, name) {
			u.say("%s is already in the list.", name)
			continue
		}
		added, stack, err := acceptRepo(ctx, u, st, name, "", false)
		if err != nil {
			return err
		}
		if !added {
			continue
		}
		chosen = append(chosen, api.RepoRef{FullName: storedRepoName(st, name), Stack: stack})
		if err := u.finishAttachment(ctx, st, chosen); err != nil {
			u.say("%s.", err.Error())
			chosen = chosen[:len(chosen)-1]
			continue
		}
	}
	if len(chosen) == 0 {
		u.say("This Board has no repositories yet.")
	}
	return u.finishAttachment(ctx, st, chosen)
}

func reposOn(c api.ConfigBody, owner string, n int) []string {
	for _, b := range c.Boards {
		if strings.EqualFold(b.Owner, owner) && b.Project == n {
			return b.Repos
		}
	}
	return nil
}

func storedRepoName(st *initState, name string) string {
	for _, r := range st.active.Body.Repos {
		if strings.EqualFold(r.FullName, name) {
			return r.FullName
		}
	}
	return name
}

// acceptRepo checks one repo. knownStack, when set, is kept and not asked again.
func acceptRepo(ctx context.Context, u *initUI, st *initState, name, knownStack string, haveStack bool) (bool, string, error) {
	c := runner.CheckRepo(ctx, st.gh, st.newHost, name)
	if c.Status != api.CheckOK {
		added, err := wizRepoProblem(ctx, u, st, name, c)
		if err != nil || !added {
			return false, "", err
		}
	} else {
		u.say("  [OK] %s%s", name, detail(c.Detail))
	}
	if haveStack {
		for _, r := range st.active.Body.Repos {
			if strings.EqualFold(r.FullName, name) && r.Stack != "" {
				return true, r.Stack, nil
			}
		}
		if knownStack != "" {
			return true, knownStack, nil
		}
	}
	for _, r := range st.active.Body.Repos {
		if strings.EqualFold(r.FullName, name) && r.Stack != "" {
			return true, r.Stack, nil
		}
	}
	stack, err := wizStack(u, name)
	return err == nil, stack, err
}

func (u *initUI) finishAttachment(ctx context.Context, st *initState, chosen []api.RepoRef) error {
	_ = ctx
	agents := st.want.EnabledAgents
	var (
		body api.ConfigBody
		plan boardPlan
		err  error
	)
	switch st.boardMode {
	case "add":
		body, plan, err = addSecondBoard(st.active.Body, st.namedOwner, st.namedProject, chosen)
	case "update":
		body, plan, err = updateBoardEntry(st.active.Body, st.namedOwner, st.namedProject, chosen, true)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	body.EnabledAgents = agents
	st.want = body
	st.attachment = append([]api.RepoRef{}, chosen...)
	st.attachmentSet = true
	st.columnIndex = plan.columnIndex
	st.warnEmptyNew = plan.warnEmptyNew
	return nil
}

func validRepoName(s string) bool {
	x := api.ConfigBody{Concurrency: 1, RetryLimit: 1, Repos: []api.RepoRef{{FullName: s}}}
	return x.Validate() == nil
}

func repoListed(rs []api.RepoRef, name string) bool {
	for _, r := range rs {
		if strings.EqualFold(r.FullName, name) {
			return true
		}
	}
	return false
}

// wizRepoProblem explains a failed repo check. If the only problem is that
// protection cannot be verified, it offers the host-side acknowledgement. It
// returns true if the repo may be added after all.
func wizRepoProblem(ctx context.Context, u *initUI, st *initState, name string, c api.Check) (bool, error) {
	u.say("  [FAIL] %s%s", name, detail(c.Detail))
	if !strings.Contains(c.Detail, "cannot be verified") {
		u.say("  I can't use this repo until that is fixed. Fix it on GitHub and add the repo again, or skip it.")
		return false, nil
	}
	u.say("")
	u.say("  GitHub won't tell me whether %s is protected. This happens on private repos", name)
	u.say("  on a free plan, where branch protection isn't offered. Without protection nothing")
	u.say("  technical stops an agent from pushing to the default branch, so only accept this")
	u.say("  if you are happy to rely on reviewing everything yourself. The choice is stored on")
	u.say("  this machine only; the web UI can never change it.")
	ok, err := u.yesNo(fmt.Sprintf("  Accept the risk for %s?", name), false)
	if err != nil || !ok {
		return false, err
	}
	st.newHost.Risk.AcknowledgedUnprotected = append(st.newHost.Risk.AcknowledgedUnprotected, name)
	if c2 := runner.CheckRepo(ctx, st.gh, st.newHost, name); c2.Status != api.CheckOK {
		u.say("  [FAIL] %s%s", name, detail(c2.Detail))
		return false, nil
	}
	u.say("  [OK] %s: accepted on this machine", name)
	return true, nil
}

func wizStack(u *initUI, repo string) (string, error) {
	u.say("  What is %s mainly written in? javascript covers Node.js, TypeScript, React and SvelteKit.", repo)
	u.say("  This picks which agents work on it.")
	items := make([]Choice, 0, len(stacks))
	for _, k := range stacks {
		items = append(items, Choice{ID: k, Label: k})
	}
	got, err := u.choose("Main language of "+repo, items, cursorFor(items, "go"))
	if err != nil {
		return "", err
	}
	return got.ID, nil
}

// ---- 5. Agents ----

// agentsFor expands a preset into agent names for the given stacks.
func agentsFor(preset int, repoStacks []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range repoStacks {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, "implementation-"+s, "reviewer-"+s)
		}
	}
	if preset >= 3 {
		out = append(out, "qa")
	}
	if preset >= 4 {
		out = append(out, "pm", "product-owner", "architect")
	}
	return out
}

func wizAgents(u *initUI, f initFlags, st *initState) error {
	u.step(5, "Which agents to switch on")
	u.say("Agents are the AI workers. Each one you enable can spend tokens on your AI")
	u.say("account when it runs, so start small. Presets:")
	u.say("")
	u.say("  1  None yet        Nothing runs. Safe while you are getting set up.")
	u.say("  2  Solo dev        An implementation agent and a reviewer for each language you added.")
	u.say("  3  Delivery team   Solo dev plus a QA agent.")
	u.say("  4  Full squad      Delivery team plus PM, Product Owner and Architect.")
	u.say("")
	u.say("In this early version agents don't do any work yet, so this choice costs nothing")
	u.say("today; it is recorded for when they do. You can change it later by running init again.")
	var stk []string
	for _, r := range st.want.Repos {
		stk = append(stk, r.Stack)
	}
	def := "1"
	cur := st.want.EnabledAgents
	if f.agents != "" {
		cur = splitList(f.agents)
	}
	items := []Choice{
		{ID: "1", Label: "None yet"},
		{ID: "2", Label: "Solo dev"},
		{ID: "3", Label: "Delivery team"},
		{ID: "4", Label: "Full squad"},
	}
	if len(cur) > 0 {
		u.say("")
		u.say("Currently enabled: %s", strings.Join(cur, ", "))
		items = append([]Choice{{ID: "0", Label: "Keep the current list"}}, items...)
		def = "0"
	}
	got, err := u.choose("Choose a preset", items, cursorFor(items, def))
	if err != nil {
		return err
	}
	switch got.ID {
	case "0":
		st.want.EnabledAgents = cur
	case "1":
		st.want.EnabledAgents = []string{}
	default:
		n, _ := strconv.Atoi(got.ID)
		st.want.EnabledAgents = agentsFor(n, stk)
	}
	if len(st.want.EnabledAgents) == 0 {
		u.say("No agents enabled.")
	} else {
		u.say("Enabled: %s", strings.Join(st.want.EnabledAgents, ", "))
	}
	return nil
}

// ---- 6. Schedule ----

func wizInterval(u *initUI, f initFlags, st *initState) error {
	u.step(6, "How often to check")
	u.say("A scheduled job on this machine will look at your board and repositories every")
	u.say("so often. If nothing changed it ends right away and spends no AI tokens.")
	u.say("This decides how often a Sweep starts. How long one agent may run is the next question.")
	u.say("Shorter means quicker reactions; 30 minutes is a good start. The minimum is %d.", config.MinIntervalMinutes)
	def := st.newHost.Schedule.IntervalMinutes
	if f.interval != 0 {
		def = f.interval
	}
	for {
		ans, err := u.ask("Minutes between checks", strconv.Itoa(def), func(s string) error {
			n, err := strconv.Atoi(s)
			if err != nil || n < config.MinIntervalMinutes || n > 24*60 {
				return fmt.Errorf("Please enter a whole number of minutes from %d to %d.", config.MinIntervalMinutes, 24*60)
			}
			return nil
		})
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(ans)
		if err != nil || n < config.MinIntervalMinutes || n > 24*60 {
			u.say("Please enter a whole number of minutes from %d to %d.", config.MinIntervalMinutes, 24*60)
			continue
		}
		st.newHost.Schedule.IntervalMinutes = n
		return nil
	}
}

// ---- 7. How long one agent may run ----

func wizRunTimeout(u *initUI, f initFlags, st *initState) error {
	u.step(7, "How long one agent may run")
	u.say("One agent stops if it is still going after this long. An implementation that")
	u.say("builds and tests can need hours. %s is the default. The shortest is %s and", config.FormatRunTimeout(config.DefaultRunTimeoutMinutes), config.FormatRunTimeout(config.MinRunTimeoutMinutes))
	u.say("the longest is %s.", config.FormatRunTimeout(config.MaxRunTimeoutMinutes))
	u.say("You can change it later with: squad config timeout %s", config.FormatRunTimeout(config.DefaultRunTimeoutMinutes))
	def := st.newHost.RunTimeoutMinutes
	if def == 0 {
		def = config.DefaultRunTimeoutMinutes
	}
	if f.runTimeout != "" {
		n, err := config.ParseRunTimeout(f.runTimeout)
		if err != nil {
			return err
		}
		def = n
	}
	for {
		ans, err := u.ask("How long one agent may run", config.FormatRunTimeout(def), func(s string) error {
			_, err := config.ParseRunTimeout(s)
			return err
		})
		if err != nil {
			return err
		}
		n, err := config.ParseRunTimeout(ans)
		if err != nil {
			u.say("%s", err.Error())
			continue
		}
		st.newHost.RunTimeoutMinutes = n
		return nil
	}
}

// ---- 8. Confirm ----

func wizConfirm(u *initUI, st *initState) (bool, error) {
	u.step(8, "Review and confirm")
	var pl []string
	for _, n := range config.KnownPlatforms {
		if pc, ok := st.newHost.Platforms[n]; ok && pc.Enabled {
			pl = append(pl, n)
		}
	}
	u.say("Here is what I will set up:")
	u.say("  AI tools:      %s", strings.Join(pl, ", "))
	if st.tokenIsNew {
		u.say("  GitHub token:  new token, stored privately (never shown)")
	} else {
		u.say("  GitHub token:  keep the stored one")
	}
	if len(st.want.Boards) > 0 {
		for _, b := range st.want.Boards {
			mark := ""
			if !(strings.EqualFold(b.Owner, st.namedOwner) && b.Project == st.namedProject) {
				mark = " (unchanged)"
			}
			repos := "none"
			if len(b.Repos) > 0 {
				repos = strings.Join(b.Repos, ", ")
			}
			u.say("  Project board: %s/%d%s: %s", b.Owner, b.Project, mark, repos)
		}
	} else if st.want.Board != nil {
		u.say("  Project board: %s/%d", st.want.Board.Owner, st.want.Board.Project)
	}
	if _, missing := github.ResolveColumns(api.MandatoryStages, st.proj.Columns); len(missing) > 0 {

		u.say("                 add columns: %s", strings.Join(missing, ", "))
	}
	if len(st.want.Repos) == 0 {
		u.say("  Repositories:  none yet")
	}
	for _, r := range st.want.Repos {
		note := ""
		if st.newHost.IsAcknowledged(r.FullName) {
			note = ", protection unverified (risk accepted here)"
		}
		u.say("  Repository:    %s (%s%s)", r.FullName, r.Stack, note)
	}
	if len(st.want.EnabledAgents) == 0 {
		u.say("  Agents:        none")
	} else {
		u.say("  Agents:        %s", strings.Join(st.want.EnabledAgents, ", "))
	}
	u.say("  Schedule:      a Sweep every %d minutes", st.newHost.Schedule.IntervalMinutes)
	u.say("  Run timeout:   %s", config.FormatRunTimeout(st.newHost.RunTimeoutMinutes))
	u.say("")
	u.say("Nothing is deleted. The schedule is installed last, once everything else worked.")
	ok, err := u.yesNo("Apply these changes?", true)
	if err != nil {
		return false, err
	}
	if !ok {
		u.say("")
		u.say("Okay, nothing was changed. Run `squad init` again whenever you're ready.")
		return false, nil
	}
	u.say("")
	return true, nil
}
