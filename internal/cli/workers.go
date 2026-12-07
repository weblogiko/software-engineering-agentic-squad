package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/gitwork"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// Limits on one Agent Run until they become configurable.
const (
	runBudgetUSD = 2.0
	runTimeout   = 30 * time.Minute
)

// stackTools are the commands an Implementation Agent may run without asking,
// by repo stack. Everything else in Bash is denied, but this is NOT a security
// boundary: go test, build and vet run code the Agent wrote (a _test.go, a
// -vettool), so granting them is granting arbitrary code execution inside the
// sandbox. What that code can read or leak is limited only by the sandbox's
// read denylist (the squad home and ~/.ssh), and anything it copies into the
// worktree is committed and pushed. See ADR 0006: the read boundary needs to
// become an allowlist, or Bash an explicit per-repo opt-in, before this is
// enabled against a repo with secrets on the host.
var stackTools = map[string][]string{
	"go": {"Bash(go test:*)", "Bash(go build:*)", "Bash(go vet:*)", "Bash(gofmt:*)"},
}

// buildWorkers returns what lets a Sweep review and revise PRs, or nil when
// the claude platform is not set up.
func buildWorkers(e *Env, p config.Paths, host config.Config, token secrets.Secret) (*runner.Workers, error) {
	pc, ok := host.Platforms["claude"]
	if !ok || !pc.Enabled {
		return nil, nil
	}
	exe := pc.Path
	if exe == "" {
		look := e.LookPath
		if look == nil {
			return nil, nil
		}
		var err error
		if exe, err = look("claude"); err != nil {
			return nil, nil
		}
	}
	cache := e.CacheDir
	if cache == "" {
		d, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("no cache directory for worktrees: %w", err)
		}
		cache = filepath.Join(d, "squad")
	}
	if !filepath.IsAbs(cache) {
		return nil, fmt.Errorf("the worktree cache %q must be an absolute path", cache)
	}
	// Compare with symlinks resolved: a cache that is a symlink into the squad
	// home passes a lexical comparison. A path that does not exist yet is
	// compared as written.
	realCache := resolved(cache)
	for _, d := range p.ProtectedPaths() {
		if rel, err := filepath.Rel(resolved(d), realCache); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("the worktree cache %s is inside the squad home, which Agents may not read", cache)
		}
	}
	gitBase := e.GitBase
	if gitBase == "" {
		gitBase = "https://github.com"
	}
	env := runenv.Scrubbed(e.Getenv, runenv.Options{})
	who := gitwork.Identity{Name: "Squad Runner", Email: "squad-runner@users.noreply.github.com"}
	if err := secrets.EnsureDir(p.LogsDir); err != nil {
		return nil, err
	}
	return &runner.Workers{PM: func(gh *github.Client) *runner.PM {
		// The PM judges text; its tool set is a single Read in an empty directory.
		pmRun := platform.ClaudeRun{
			Exe: exe, MaxBudgetUSD: runBudgetUSD, Timeout: runTimeout,
			DenyRead: p.ProtectedPaths(), Env: env,
		}
		return &runner.PM{GH: gh, Claude: pmRun, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}
	}, PO: func(gh *github.Client) *runner.ProductOwner {
		// Like the PM, the Product Owner judges text: one Read, empty directory.
		poRun := platform.ClaudeRun{
			Exe: exe, MaxBudgetUSD: runBudgetUSD, Timeout: runTimeout,
			DenyRead: p.ProtectedPaths(), Env: env,
		}
		return &runner.ProductOwner{GH: gh, Claude: poRun, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}
	}, Architect: func(repo string, gh *github.Client) (*runner.Architect, error) {
		// Read-only checkout of the repo's default branch; the Run itself
		// narrows the tools to Read, Glob and Grep.
		safe := strings.ReplaceAll(repo, "/", "__")
		git := &gitwork.Repo{Cache: filepath.Join(cache, "repos", safe+".git"), Remote: gitBase + "/" + repo + ".git", Token: token}
		archRun := platform.ClaudeRun{
			Exe: exe, MaxBudgetUSD: runBudgetUSD, Timeout: runTimeout,
			DenyRead: p.ProtectedPaths(), Env: env,
		}
		return &runner.Architect{GH: gh, Git: git, Claude: archRun, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}, nil
	}, For: func(repo, stack string, gh *github.Client) (*runner.Implementer, *runner.Reviewer, error) {
		safe := strings.ReplaceAll(repo, "/", "__")
		git := &gitwork.Repo{Cache: filepath.Join(cache, "repos", safe+".git"), Remote: gitBase + "/" + repo + ".git", Token: token}
		tmpl := platform.ClaudeRun{
			Exe: exe, MaxBudgetUSD: runBudgetUSD, Timeout: runTimeout,
			DenyRead: p.ProtectedPaths(), Env: env,
		}
		impl := tmpl
		impl.Tools = []string{"Read", "Edit", "Write", "Glob", "Grep"}
		impl.Allowed = []string{"Read", "Edit", "Write", "Glob", "Grep"}
		if extra := stackTools[stack]; len(extra) > 0 {
			impl.Tools = append(impl.Tools, "Bash")
			impl.Allowed = append(impl.Allowed, extra...)
		}
		work := filepath.Join(cache, "work")
		return &runner.Implementer{GH: gh, Git: git, Claude: impl, WorkRoot: work, LogDir: p.LogsDir, Who: who},
			&runner.Reviewer{GH: gh, Git: git, Claude: tmpl, WorkRoot: work, LogDir: p.LogsDir}, nil
	}}, nil
}

// resolved is path with symlinks resolved, or path itself when it cannot be
// (for instance because it does not exist yet).
func resolved(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}
