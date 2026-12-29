// Package cli dispatches the subcommands of the single `squad` binary
// (ADR 0005): init, sweep, status, hub, user, config, uninstall and version.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/schedule"
)

// Version is set at build time with -ldflags "-X .../internal/cli.Version=...".
var Version = "dev"

// Env is everything a command needs from the outside world, so tests can
// replace it.
type Env struct {
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Getenv   func(string) string
	UserHome func() (string, error)
	// IsTerminal reports whether Stdin is an interactive terminal.
	IsTerminal func() bool
	// ReadPassword reads a line from the terminal without echo.
	// Tests use it to script hidden answers; production uses Prompt.
	ReadPassword func(prompt string) (string, error)
	// Prompt is the interactive UI. Nil means promptui on Stdin/Stdout.
	Prompt Prompter

	// Overrides for tests; nil or empty means the real thing.
	GitHubBase string
	// GitBase is where repositories are cloned from (default https://github.com).
	GitBase string
	// CacheDir holds git caches and Run worktrees (default: the user cache dir).
	// It must not be inside the squad home, which Agents may not read.
	CacheDir string
	Now      func() time.Time
	LookPath func(string) (string, error)
	Exec     platform.Exec
	// Used by `squad init` to install the schedule.
	GOOS        string
	Executable  func() (string, error)
	UID         int
	ScheduleCmd schedule.Cmd
}

func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Paths resolves the squad home layout for this environment.
func (e *Env) Paths() (config.Paths, error) {
	return config.ResolvePaths(e.Getenv, e.UserHome)
}

// errUsage marks an error caused by wrong arguments (exit code 2).
type errUsage struct{ msg string }

func (e errUsage) Error() string { return e.msg }

func usageErr(format string, a ...any) error { return errUsage{fmt.Sprintf(format, a...)} }

type command struct {
	summary string
	usage   string
	run     func(ctx context.Context, e *Env, args []string) error
}

func commands() map[string]command {
	return map[string]command{
		"init":      {summary: "set up this machine (idempotent)", usage: "squad init [flags]", run: runInit},
		"sweep":     {summary: "run one Sweep: pre-flight, fetch, review and revise squad PRs", usage: "squad sweep", run: runSweep},
		"status":    {summary: "show the last Sweep, the schedule, and Needs Human", usage: "squad status", run: runStatus},
		"hub":       {summary: "run the Hub (UI and Runner API)", usage: "squad hub serve", run: runHub},
		"user":      {summary: "manage Hub users (add, passwd, remove, list)", usage: "squad user add|passwd|remove|list <name>", run: runUser},
		"config":    {summary: "show or change host settings (AI platform, agent run timeout)", usage: "squad config platform [claude|grok] [--path absolute-path]\n       squad config timeout [duration]", run: runConfig},
		"uninstall": {summary: "remove the schedule and binary (--purge: and the data)", usage: "squad uninstall [--purge] [--keep-binary] [--yes]", run: runUninstall},
		"version":   {summary: "print the version", usage: "squad version", run: runVersion},
	}
}

// Run executes the command line (args excludes the program name) and returns
// the process exit code: 0 success, 1 failure, 2 usage error.
func Run(ctx context.Context, args []string, e *Env) int {
	if len(args) == 0 {
		printHelp(e.Stderr)
		return 2
	}
	name := args[0]
	if name == "help" || name == "-h" || name == "--help" {
		printHelp(e.Stdout)
		return 0
	}
	cmd, ok := commands()[name]
	if !ok {
		fmt.Fprintf(e.Stderr, "squad: unknown command %q\n\n", name)
		printHelp(e.Stderr)
		return 2
	}
	err := cmd.run(ctx, e, args[1:])
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintf(e.Stdout, "usage: %s\n", cmd.usage)
		return 0
	}
	var u errUsage
	if errors.As(err, &u) {
		fmt.Fprintf(e.Stderr, "squad %s: %s\nusage: %s\n", name, u.msg, cmd.usage)
		return 2
	}
	fmt.Fprintf(e.Stderr, "squad %s: %v\n", name, err)
	return 1
}

func printHelp(w io.Writer) {
	fmt.Fprintln(w, "squad: Software Engineering Agentic Squad\n\nUsage: squad <command> [arguments]\n\nCommands:")
	cmds := commands()
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-9s %s\n", n, cmds[n].summary)
	}
	fmt.Fprintln(w, "\nEnvironment:\n  SQUAD_HOME  absolute path of the squad home (default ~/.squad)")
}

func runVersion(_ context.Context, e *Env, args []string) error {
	if len(args) != 0 {
		return usageErr("takes no arguments")
	}
	fmt.Fprintln(e.Stdout, "squad", Version)
	return nil
}

// newFlagSet returns a FlagSet that reports errors as usage errors instead of
// printing and exiting.
func newFlagSet(name string, e *Env) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageErr("%s", strings.TrimSpace(err.Error()))
	}
	return nil
}
