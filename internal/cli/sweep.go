package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// runSweep is `squad sweep`: one Sweep: pre-flight and fetch, then, for the Agents
// the Hub has enabled, reviewing and revising open squad PRs.
func runSweep(ctx context.Context, e *Env, args []string) error {
	fs := newFlagSet("sweep", e)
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
	host, _, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	for _, d := range []string{p.Root, p.RunDir} {
		if err := secrets.EnsureDir(d); err != nil {
			return err
		}
	}

	// The local lock comes first: an overlapping Sweep exits here, with no
	// network call at all (ADR 0001).
	lock, err := runner.AcquireLock(p.LockFile, e.now())
	var locked *runner.ErrLocked
	if errors.As(err, &locked) {
		fmt.Fprintf(e.Stdout, "skipped: %v\n", locked)
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Release()

	secret, err := secrets.Read(p.HubRunnerSecretFile)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return fmt.Errorf("the Hub-Runner secret does not exist yet; run `squad init` (and start the Hub with `squad hub serve`)")
		}
		return err
	}
	hubc, err := runner.NewHubClient(host.Hub.RunnerListen, secret, nil)
	if err != nil {
		return err
	}
	lookPath := e.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	run := e.Exec
	if run == nil {
		run = platform.OSExec(os.TempDir())
	}
	sw := &runner.Sweep{
		Paths: p, Host: host, Hub: hubc,
		NewGitHub: func(t secrets.Secret) *github.Client { return github.New(t, e.GitHubBase, nil) },
		Exec:      run, LookPath: lookPath, Getenv: e.Getenv, Now: e.now,
		Out: e.Stdout, Log: slog.New(slog.NewTextHandler(e.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
	if tok, terr := secrets.Read(p.RunnerTokenFile); terr == nil {
		w, werr := buildWorkers(e, p, host, tok)
		if werr != nil {
			// Degrade to a read-only Sweep instead of aborting: an abort would skip
			// pre-flight, fetch and the lease, so the Hub would see nothing and the
			// Operator's only signal would be the scheduler's stderr.
			fmt.Fprintf(e.Stderr, "agents are off for this Sweep: %v\n", werr)
		} else {
			sw.Workers = w
		}
	}
	res, err := sw.Run(ctx)
	if res.Skipped != "" {
		fmt.Fprintf(e.Stdout, "skipped: %s\n", res.Skipped)
		return nil
	}
	return err
}
