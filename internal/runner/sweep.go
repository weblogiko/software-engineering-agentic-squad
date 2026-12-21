package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// Fetch limits keep one Sweep bounded however large a Board or repo is.
const (
	maxItems = 1000
	// finishSummaryMax matches Store.FinishSweep. A larger body is refused
	// and the lease stays until it expires, so later Sweeps are skipped.
	finishSummaryMax = 16 << 10
)

// Sweep is one scheduled execution of the Runner. In M1a it does pre-flight
// and fetch only: it makes no LLM calls and writes nothing to GitHub.
type Sweep struct {
	Paths config.Paths
	Host  config.Config
	Hub   *HubClient
	// NewGitHub builds the GitHub client from the token.
	NewGitHub func(token secrets.Secret) *github.Client
	Exec      platform.Exec
	LookPath  func(string) (string, error)
	Getenv    func(string) string
	Now       func() time.Time
	Out       io.Writer
	Log       *slog.Logger
	// Workers, when set, lets the Sweep review and revise open squad PRs.
	// Nil keeps the Sweep read-only.
	Workers *Workers
	// StartedBy is manual or scheduled. Empty is stored as unknown.
	StartedBy string

	viewer string // the Runner's GitHub login, read on first use (selfLogin)
	// snap is the Board as last read this Sweep; a started Run invalidates it
	// (boardNow). freshReads counts the Tickets re-read before a Run this
	// Sweep (freshTicket).
	snap       boardSnapshot
	freshReads int
	// workGH, workBoard and workCfg are set for the duration of work so a
	// retry-cap refusal can move the card. handed lists Tickets this Sweep
	// already put in Needs Human for that reason: closing the failure streak
	// would otherwise let a later PR for the same Ticket start a Run.
	workGH    *github.Client
	workBoard *github.Project
	workCfg   api.ConfigBody
	// workBoards is the shape-2 read. Pull-request work is not per Board, so a
	// retry-cap refusal looks up the one Board that holds the Ticket.
	workBoards []sweepBoard
	handed     map[string]bool
}

// Summary is what a Sweep fetched. It holds counts only: Ticket and PR text is
// untrusted and is never copied into logs or the summary.
type Summary struct {
	BoardItems     int            `json:"board_items"`
	PerStage       map[string]int `json:"per_stage"`
	IgnoredColumns int            `json:"ignored_items"`
	NoStatus       int            `json:"no_status"`
	Truncated      bool           `json:"truncated"`
	// boardTruncated is the Board page bound alone. Truncated also covers an
	// open-PR page, which does not hide child cards, so the parent hand-back
	// looks at this and not at Truncated. It is not part of the sweep event.
	boardTruncated bool
	OpenPRs        map[string]int `json:"open_prs"`
	ActiveRepos    []string       `json:"active_repos"`
	// Boards names each Board on a shape-2 body. A shape-1 summary leaves it
	// empty, so the record stays the shape it has today (ADR 0007).
	Boards []BoardFetch `json:"boards,omitempty"`
}

// BoardFetch is one Board's page in a multi-Board fetch record.
type BoardFetch struct {
	Owner     string `json:"owner"`
	Project   int    `json:"project"`
	Items     int    `json:"items"`
	Truncated bool   `json:"truncated"`
}

// Result is the outcome of a Sweep.
type Result struct {
	SweepID string
	Checks  []api.Check
	Summary Summary
	// Fatal is set when pre-flight failed in a way that stops the Sweep.
	Fatal []string
	// Work is what the Sweep did with open squad PRs; nil when it only read.
	Work *WorkSummary
	// Skipped is set when the Sweep did not start for a benign reason
	// (lease held elsewhere, or paused).
	Skipped string
}

// ErrPreflightFailed is returned when a fatal pre-flight check failed.
var ErrPreflightFailed = errors.New("pre-flight failed; nothing was fetched")

func (s *Sweep) say(format string, a ...any) { fmt.Fprintf(s.Out, format+"\n", a...) }

// finishSummary is the body stored with the lease release. The per-Board
// list is omitted when the whole body would be refused, so a valid config
// can still finish. Counts stay. The Sweep log already named each Board.
func finishSummary(res Result) map[string]any {
	summary := map[string]any{"checks": len(res.Checks), "fatal": res.Fatal}
	if res.Summary.PerStage != nil {
		summary["fetched"] = res.Summary
	}
	if res.Work != nil {
		summary["work"] = res.Work
	}
	if summaryFits(summary) {
		return summary
	}
	if fetched, ok := summary["fetched"].(Summary); ok && len(fetched.Boards) > 0 {
		summary["boards_omitted"] = len(fetched.Boards)
		fetched.Boards = nil
		summary["fetched"] = fetched
	}
	if summaryFits(summary) {
		return summary
	}
	delete(summary, "work")
	if summaryFits(summary) {
		return summary
	}
	delete(summary, "fetched")
	delete(summary, "boards_omitted")
	summary["summary_truncated"] = true
	return summary
}

func summaryFits(v any) bool {
	raw, err := json.Marshal(v)
	return err == nil && len(raw) <= finishSummaryMax
}

// Run executes the Sweep. The caller holds the local lock.
func (s *Sweep) Run(ctx context.Context) (Result, error) {
	var res Result

	// 1. The Hub must be reachable; if not, do nothing (ADR 0001).
	if err := s.Hub.Health(ctx); err != nil {
		return res, fmt.Errorf("the Hub is not reachable, so this Sweep does nothing: %w", err)
	}

	// 2. Configuration, validated; fall back to the last good one.
	cfg, ver, usedCache, err := s.loadConfig(ctx)
	if err != nil {
		return res, err
	}

	// 3. The Sweep lease.
	start, err := s.Hub.StartSweep(ctx, s.StartedBy)
	switch {
	case IsHubCode(err, api.ErrSweepActive):
		res.Skipped = "another Sweep holds the lease on the Hub"
		return res, nil
	case IsHubCode(err, api.ErrPaused):
		res.Skipped = "the Hub is paused by an Operator"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("start Sweep: %w", err)
	}
	res.SweepID = start.ID
	s.say("Sweep %s started (config version %d)", start.ID, start.ConfigVersion)

	hbCtx, stopHeartbeat := context.WithCancel(ctx)
	defer stopHeartbeat()
	go s.heartbeat(hbCtx, start.ID, time.Duration(start.HeartbeatIntervalSeconds)*time.Second, stopHeartbeat)

	finishStatus := "finished"
	defer func() {
		// Release the lease even if the Sweep was interrupted.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.Hub.FinishSweep(fctx, start.ID, finishStatus, finishSummary(res)); err != nil {
			s.Log.Warn("finish sweep", "err", err)
		}
	}()

	// The lease records the version that was active when it was taken. A publish
	// between the first load and the lease is the body this Sweep works; one
	// that arrives after the second load waits for the next Sweep (ADR 0007).
	if start.ConfigVersion != ver {
		cfg, _, usedCache, err = s.loadConfig(ctx)
		if err != nil {
			finishStatus = "failed"
			return res, err
		}
	}

	// 4. Pre-flight.

	checks, fatal, boards, activeRepos, gh := s.preflight(ctx, cfg, usedCache)
	res.Checks, res.Fatal = checks, fatal
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	if err := s.Hub.Preflight(pctx, start.ID, checks); err != nil {
		s.Log.Warn("record pre-flight", "err", err)
	}
	cancel()
	for _, c := range checks {
		s.say("  [%s] %s%s", strings.ToUpper(c.Status), c.Name, detailSuffix(c.Detail))
	}
	if len(fatal) > 0 {
		finishStatus = "failed"
		return res, fmt.Errorf("%w: %s", ErrPreflightFailed, strings.Join(fatal, "; "))
	}

	// 5. Fetch.
	sum, err := s.fetch(ctx, gh, boards, activeRepos)
	res.Summary = sum
	if err != nil {
		finishStatus = "failed"
		return res, fmt.Errorf("fetch: %w", err)
	}
	s.report(ctx, start.ID, sum)
	if s.Workers != nil && s.Workers.For != nil {
		var ws WorkSummary
		if len(boards) == 1 && !boards[0].explicit {
			ws = s.work(ctx, start.ID, gh, &boards[0].project, cfg, boards[0].items, activeRepos, boards[0].truncated)
		} else {
			ws = s.workExplicit(ctx, start.ID, gh, cfg, boards, activeRepos)
		}
		res.Work = &ws
		s.say("Worked on %d squad PR(s): %d review(s), %d revision(s), %d waiting, %d need a human, %d refused, %d failed, %d Architect gate(s); started %d Agent(s) on Board Tickets.",
			ws.Looked, ws.Reviews, ws.Revisions, ws.Waiting, ws.NeedsHuman, ws.Refused, ws.Failed, ws.Gates, ws.Dispatched)
	} else {
		// work announces these when Agents run. A fetched Board with no
		// Agents still has to close the failure streak.
		s.reportNeedsHuman(ctx, start.ID, boards)
	}
	return res, nil
}

func detailSuffix(d string) string {
	if d == "" {
		return ""
	}
	return ": " + oneLine(d)
}

// oneLine makes remote text safe for a terminal: no control characters, bounded.
func oneLine(s string) string {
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

func (s *Sweep) heartbeat(ctx context.Context, id string, every time.Duration, stop context.CancelFunc) {
	if every <= 0 {
		every = api.HeartbeatInterval
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.Hub.SweepHeartbeat(ctx, id); err != nil {
				s.Log.Warn("sweep heartbeat", "err", err)
				if IsHubCode(err, api.ErrConflict) || IsHubCode(err, api.ErrNotFound) {
					stop() // the lease is gone; stop working
					return
				}
			}
		}
	}
}

// loadConfig fetches and validates the Hub's config. If it is invalid the last
// good one is used and an event is reported.
func (s *Sweep) loadConfig(ctx context.Context) (api.ConfigBody, int, bool, error) {
	resp, err := s.Hub.Config(ctx)
	if err == nil {
		if verr := resp.Body.Validate(); verr == nil {
			s.cacheConfig(resp)
			return resp.Body, resp.Version, false, nil
		} else {
			err = fmt.Errorf("config version %d is invalid: %w", resp.Version, verr)
		}
	}
	_ = s.Hub.Event(ctx, api.EventRequest{Kind: "config.invalid", Message: oneLine(err.Error())})
	if cached, ok := s.readCache(); ok {
		s.say("warning: %v; using the last valid configuration (version %d)", err, cached.Version)
		return cached.Body, cached.Version, true, nil
	}
	return api.ConfigBody{}, 0, false, fmt.Errorf("no usable configuration: %w", err)
}

func (s *Sweep) cacheConfig(c api.ConfigResponse) {
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	if err := secrets.EnsureDir(filepath.Dir(s.Paths.ConfigCache)); err != nil {
		return
	}
	tmp := s.Paths.ConfigCache + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, s.Paths.ConfigCache)
	}
}

func (s *Sweep) readCache() (api.ConfigResponse, bool) {
	b, err := os.ReadFile(s.Paths.ConfigCache)
	if err != nil {
		return api.ConfigResponse{}, false
	}
	var c api.ConfigResponse
	if json.Unmarshal(b, &c) != nil || c.Body.Validate() != nil {
		return api.ConfigResponse{}, false
	}
	return c, true
}

// preflight runs every check. fatal lists those that stop the Sweep.
func (s *Sweep) preflight(ctx context.Context, cfg api.ConfigBody, usedCache bool) (checks []api.Check, fatal []string, boards []sweepBoard, active []string, gh *github.Client) {
	add := func(c api.Check, isFatal bool) {
		checks = append(checks, c)
		if isFatal && c.Status == api.CheckFail {
			fatal = append(fatal, c.Name)
		}
	}
	if usedCache {
		add(api.Check{Name: "config: valid", Status: api.CheckWarn, Detail: "the Hub's configuration is invalid; using the last valid one"}, false)
	} else {
		add(api.Check{Name: "config: valid", Status: api.CheckOK}, false)
	}

	// AI platforms: free login checks only. A failing platform does not stop
	// the Sweep; Runs on it will be refused later.
	env := runenv.Scrubbed(s.Getenv, runenv.Options{})
	enabled := 0
	for _, name := range config.KnownPlatforms {
		p, ok := s.Host.Platforms[name]
		if !ok || !p.Enabled {
			continue
		}
		enabled++
		switch name {
		case "claude":
			for _, c := range platform.Claude(ctx, s.Exec, s.LookPath, p.Path, env) {
				add(c, false)
			}
		case "grok":
			for _, c := range platform.Grok(ctx, s.Exec, p.Path, env) {
				add(c, false)
			}
		}
	}
	if enabled == 0 {
		add(api.Check{Name: "platforms: enabled", Status: api.CheckWarn, Detail: "no AI platform is enabled in the host config"}, false)
	}

	// GitHub token and scopes (decision 41): classic token with repo and project.
	token, err := secrets.Read(s.Paths.RunnerTokenFile)
	if err != nil {
		hint := ""
		if errors.Is(err, secrets.ErrNotFound) {
			hint = "; run: squad init"
		}
		add(api.Check{Name: "github: token", Status: api.CheckFail, Detail: oneLine(err.Error()) + hint}, true)
		return
	}
	gh = s.NewGitHub(token)
	viewer, err := gh.Viewer(ctx)
	if err != nil {
		add(api.Check{Name: "github: token", Status: api.CheckFail, Detail: oneLine(err.Error())}, true)
		return
	}
	add(api.Check{Name: "github: token", Status: api.CheckOK, Detail: "valid for " + oneLine(viewer.Login)}, false)
	switch {
	case !viewer.HasScopeHeader:
		add(api.Check{Name: "github: token scopes", Status: api.CheckFail,
			Detail: "fine-grained tokens are not supported in M1; use a classic token with the repo and project scopes"}, true)
		return
	case !viewer.HasScope("repo") || !viewer.HasScope("project"):
		add(api.Check{Name: "github: token scopes", Status: api.CheckFail,
			Detail: fmt.Sprintf("the token needs the repo and project scopes; it has: %s. Fix: gh auth refresh -s project", strings.Join(viewer.Scopes, ", "))}, true)
		return
	}
	add(api.Check{Name: "github: token scopes", Status: api.CheckOK, Detail: "repo and project"}, false)

	// Every Board. One that cannot be read, or that lacks a mandatory column,
	// fails the whole Sweep before fetch. A shape-1 body keeps the check names
	// it has today; a shape-2 body names the Board (ADR 0007).
	boards = boardsFrom(cfg)
	if len(boards) == 0 {
		add(api.Check{Name: "board: configured", Status: api.CheckFail, Detail: "no Board is configured; run: squad init"}, true)
		return
	}
	failed := false
	for i := range boards {
		b := &boards[i]
		proj, err := gh.FindProject(ctx, b.ref.Owner, b.ref.Project)
		if err != nil {
			add(api.Check{Name: b.checkName("project"), Status: api.CheckFail, Detail: oneLine(err.Error())}, true)
			failed = true
			continue
		}
		add(api.Check{Name: b.checkName("project"), Status: api.CheckOK, Detail: fmt.Sprintf("%s project %d", oneLine(proj.Owner), proj.Number)}, false)
		b.project = proj
		have := map[string]bool{}
		for _, o := range proj.Columns {
			have[o.Name] = true
		}
		var missing []string
		for _, st := range api.MandatoryStages {
			if !have[b.ref.Columns[st]] {
				missing = append(missing, st)
			}
		}
		if len(missing) > 0 {
			add(api.Check{Name: b.checkName("columns"), Status: api.CheckFail,
				Detail: "no column for: " + strings.Join(missing, ", ") + "; run: squad init"}, true)
			failed = true
			continue
		}
		add(api.Check{Name: b.checkName("columns"), Status: api.CheckOK, Detail: "all mandatory Stages are mapped to columns"}, false)
	}
	if failed {
		return
	}

	// Repos: access and default-branch protection (ADR 0002).
	for _, r := range cfg.Repos {
		c := s.checkRepo(ctx, gh, r.FullName)
		add(c, false)
		if c.Status == api.CheckOK {
			active = append(active, r.FullName)
		}
	}
	if len(cfg.Repos) == 0 {
		add(api.Check{Name: "repos: configured", Status: api.CheckWarn, Detail: "no monitored repos are configured"}, false)
	}
	return
}

func (s *Sweep) checkRepo(ctx context.Context, gh *github.Client, full string) api.Check {
	return CheckRepo(ctx, gh, s.Host, full)
}

// CheckRepo verifies that the token can work in a repo and that its default
// branch is protected (ADR 0002). `squad init` and every Sweep use it, so both
// give the same answer.
func CheckRepo(ctx context.Context, gh *github.Client, host config.Config, full string) api.Check {
	name := "repo " + full + ": access and protection"
	fail := func(d string) api.Check { return api.Check{Name: name, Status: api.CheckFail, Detail: d, Repo: full} }
	info, err := gh.Repo(ctx, full)
	if errors.Is(err, github.ErrNotFound) {
		return fail("repository not found, or the token cannot see it")
	}
	if err != nil {
		return fail(oneLine(err.Error()))
	}
	switch {
	case info.Archived:
		return fail("the repository is archived")
	case !info.CanPush:
		return fail("the token cannot push to this repository")
	}
	prot, err := gh.BranchProtection(ctx, full, info.DefaultBranch)
	if err != nil {
		return fail(oneLine(err.Error()))
	}
	switch prot.State {
	case github.Protected:
		if !prot.ConversationResolution {
			return fail(info.DefaultBranch + " is protected but does not require conversation resolution (ADR 0002)")
		}
		return api.Check{Name: name, Status: api.CheckOK, Repo: full, Detail: info.DefaultBranch + " is protected and requires resolved conversations"}
	case github.Unverifiable:
		if host.IsAcknowledged(full) {
			return api.Check{Name: name, Status: api.CheckOK, Repo: full,
				Detail: "protection of " + info.DefaultBranch + " cannot be verified here; the risk was acknowledged on the host"}
		}
		return fail("protection of " + info.DefaultBranch + " cannot be verified (" + oneLine(prot.Detail) + "); to accept the risk, add the repo to risk.acknowledged_unprotected in the host config")
	default:
		return fail(info.DefaultBranch + " is not protected")
	}
}

// fetch reads every Board, in stored order, and the open pull requests. It only reads.
func (s *Sweep) fetch(ctx context.Context, gh *github.Client, boards []sweepBoard, active []string) (Summary, error) {
	sum := Summary{PerStage: map[string]int{}, OpenPRs: map[string]int{}, ActiveRepos: active}
	for i := range boards {
		b := &boards[i]
		items, more, err := gh.ListItems(ctx, b.project.ID, maxItems)
		if err != nil {
			return sum, err
		}
		b.items, b.truncated = items, more
		sum.BoardItems += len(items)
		sum.Truncated = sum.Truncated || more
		sum.boardTruncated = sum.boardTruncated || more
		countBoard(&sum, b.ref.Columns, items)
		if b.explicit {
			sum.Boards = append(sum.Boards, BoardFetch{Owner: b.ref.Owner, Project: b.ref.Project, Items: len(items), Truncated: more})
		}
	}
	for _, repo := range active {
		prs, more, err := gh.OpenPRs(ctx, repo)
		if err != nil {
			return sum, fmt.Errorf("open PRs of %s: %w", repo, err)
		}
		sum.OpenPRs[repo] = len(prs)
		sum.Truncated = sum.Truncated || more
	}
	return sum, nil
}

func countBoard(sum *Summary, columns map[string]string, items []github.Item) {
	stageOf := map[string]string{}
	for st, col := range columns {
		stageOf[col] = st
	}
	for _, it := range items {
		switch st, ok := stageOf[it.Status]; {
		case it.Status == "":
			sum.NoStatus++
		case ok:
			sum.PerStage[st]++
		default:
			sum.IgnoredColumns++ // other columns are ignored (decision 23)
		}
	}
}

func (s *Sweep) report(ctx context.Context, sweepID string, sum Summary) {
	s.say("Fetched %d Board item(s)%s:", sum.BoardItems, map[bool]string{true: " (truncated)", false: ""}[sum.Truncated])
	for _, b := range sum.Boards {
		extra := ""
		if b.Truncated {
			extra = " (truncated)"
		}
		s.say("  %s/%d: %d item(s)%s", b.Owner, b.Project, b.Items, extra)
	}

	stages := append(append([]string{}, api.MandatoryStages...), api.OptionalStages...)
	for _, st := range stages {
		if n := sum.PerStage[st]; n > 0 {
			s.say("  %-12s %d", st, n)
		}
	}
	if sum.NoStatus > 0 {
		s.say("  %-12s %d", "(no status)", sum.NoStatus)
	}
	if sum.IgnoredColumns > 0 {
		s.say("  %-12s %d", "(ignored)", sum.IgnoredColumns)
	}
	repos := make([]string, 0, len(sum.OpenPRs))
	for r := range sum.OpenPRs {
		repos = append(repos, r)
	}
	sort.Strings(repos)
	for _, r := range repos {
		s.say("  %s: %d open PR(s)", r, sum.OpenPRs[r])
	}
	data := map[string]any{}
	b, _ := json.Marshal(sum)
	_ = json.Unmarshal(b, &data)
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = s.Hub.Event(ectx, api.EventRequest{Kind: "sweep.fetched", SweepID: sweepID, Message: fmt.Sprintf("%d board items", sum.BoardItems), Data: data})
}
