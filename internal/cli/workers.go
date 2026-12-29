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

// runBudgetUSD is the Claude spend cap for one Agent Run. How long the run
// may last comes from the host config.
const runBudgetUSD = 2.0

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

// buildWorkers returns what lets a Sweep launch Agent Runs, or nil when no
// platform is set up. The launcher is the one platform squad init enabled.
func buildWorkers(e *Env, p config.Paths, host config.Config, token secrets.Secret) (*runner.Workers, error) {
	exe, grok, err := workerExe(e, host)
	if err != nil || exe == "" {
		return nil, err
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
	platformName := "claude"
	if grok {
		platformName = "grok"
	}
	tmpl := func() launchTmpl { return newLaunch(exe, grok, p, env, host.RunTimeout()) }
	return &runner.Workers{Platform: platformName, PM: func(gh *github.Client) *runner.PM {
		// The PM judges text; its tool set is a single Read in an empty directory.
		run := tmpl()
		return &runner.PM{GH: gh, Claude: run.claude, Grok: run.grok, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}
	}, PO: func(gh *github.Client) *runner.ProductOwner {
		// Like the PM, the Product Owner judges text: one Read, empty directory.
		run := tmpl()
		return &runner.ProductOwner{GH: gh, Claude: run.claude, Grok: run.grok, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}
	}, Architect: func(repo string, gh *github.Client) (*runner.Architect, error) {
		// Read-only checkout of the repo's default branch; the Run itself
		// narrows the tools to Read, Glob and Grep.
		safe := strings.ReplaceAll(repo, "/", "__")
		git := &gitwork.Repo{Cache: filepath.Join(cache, "repos", safe+".git"), Remote: gitBase + "/" + repo + ".git", Token: token}
		run := tmpl()
		return &runner.Architect{GH: gh, Git: git, Claude: run.claude, Grok: run.grok, WorkRoot: filepath.Join(cache, "work"), LogDir: p.LogsDir}, nil
	}, For: func(repo, stack string, gh *github.Client) (*runner.Implementer, *runner.Reviewer, error) {
		safe := strings.ReplaceAll(repo, "/", "__")
		git := &gitwork.Repo{Cache: filepath.Join(cache, "repos", safe+".git"), Remote: gitBase + "/" + repo + ".git", Token: token}
		impl := tmpl()
		tools := []string{"Read", "Edit", "Write", "Glob", "Grep"}
		allowed := []string{"Read", "Edit", "Write", "Glob", "Grep"}
		if extra := stackTools[stack]; len(extra) > 0 {
			tools = append(tools, "Bash")
			allowed = append(allowed, extra...)
		}
		if impl.grok != nil {
			impl.grok.Tools, impl.grok.Allowed = tools, allowed
		} else {
			impl.claude.Tools, impl.claude.Allowed = tools, allowed
		}
		review := tmpl()
		work := filepath.Join(cache, "work")
		return &runner.Implementer{GH: gh, Git: git, Claude: impl.claude, Grok: impl.grok, WorkRoot: work, LogDir: p.LogsDir, Who: who},
			&runner.Reviewer{GH: gh, Git: git, Claude: review.claude, Grok: review.grok, WorkRoot: work, LogDir: p.LogsDir}, nil
	}}, nil
}

// workerExe picks the CLI a Sweep launches: the single platform squad init
// enabled. None means Agents stay off. More than one is a broken host config,
// not a reason to prefer Claude or fall back to Grok.
func workerExe(e *Env, host config.Config) (exe string, grok bool, err error) {
	on := host.EnabledPlatforms()
	switch len(on) {
	case 0:
		return "", false, nil
	case 1:
	default:
		return "", false, fmt.Errorf("the host config enables more than one AI platform (%s); squad init selects one, and that is the one a Sweep launches", strings.Join(on, ", "))
	}
	name := on[0]
	pc := host.Platforms[name]
	switch name {
	case "grok":
		if pc.Path == "" || !filepath.IsAbs(pc.Path) {
			return "", false, fmt.Errorf("platforms.grok.path must be the absolute path of the agent command")
		}
		return pc.Path, true, nil
	case "claude":
		exe = pc.Path
		if exe == "" {
			if e.LookPath == nil {
				return "", false, nil
			}
			if exe, err = e.LookPath("claude"); err != nil {
				return "", false, nil
			}
		}
		return exe, false, nil
	default:
		return "", false, fmt.Errorf("platforms: %q is not a launcher this Sweep knows", name)
	}
}

// launchTmpl is the Claude template or the agent-command template, never both.
type launchTmpl struct {
	claude platform.ClaudeRun
	grok   *platform.GrokRun
}

func newLaunch(exe string, grok bool, p config.Paths, env []string, timeout time.Duration) launchTmpl {
	if grok {
		return launchTmpl{grok: &platform.GrokRun{
			Exe: exe, Timeout: timeout, DenyRead: p.ProtectedPaths(), Env: env,
		}}
	}
	return launchTmpl{claude: platform.ClaudeRun{
		Exe: exe, MaxBudgetUSD: runBudgetUSD, Timeout: timeout,
		DenyRead: p.ProtectedPaths(), Env: env,
	}}
}

// resolved is path with symlinks resolved, or path itself when it cannot be
// (for instance because it does not exist yet).
func resolved(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}
