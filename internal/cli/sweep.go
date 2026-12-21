package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

const sweepTriggerEnv = "SQUAD_SWEEP_TRIGGER"

// sweepTrigger is scheduled only when the OS job set the marker. Anything
// else, including a person typing `squad sweep`, is manual.
func sweepTrigger(getenv func(string) string) string {
	if getenv != nil && getenv(sweepTriggerEnv) == api.SweepScheduled {
		return api.SweepScheduled
	}
	return api.SweepManual
}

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
	trigger := sweepTrigger(e.Getenv)
	started := e.now().Unix()
	record := func(outcome, detail string) {
		if err := runner.WriteLastAttempt(p.LastSweepFile, runner.LastAttempt{
			StartedAt: started, FinishedAt: e.now().Unix(), Trigger: trigger, Outcome: outcome, Detail: detail,
		}); err != nil {
			fmt.Fprintf(e.Stderr, "cannot record the last Sweep attempt: %v\n", err)
		}
	}
	if err := runner.WriteLastAttempt(p.LastSweepFile, runner.LastAttempt{
		StartedAt: started, Trigger: trigger, Outcome: runner.AttemptStarted,
	}); err != nil {
		fmt.Fprintf(e.Stderr, "cannot record the last Sweep attempt: %v\n", err)
	}

	host, _, err := config.Load(p.ConfigFile)
	if err != nil {
		record(runner.AttemptFailed, err.Error())
		return err
	}
	for _, d := range []string{p.Root, p.RunDir} {
		if err := secrets.EnsureDir(d); err != nil {
			record(runner.AttemptFailed, err.Error())
			return err
		}
	}

	// The local lock comes first: an overlapping Sweep exits here, with no
	// network call at all (ADR 0001).
	lock, err := runner.AcquireLock(p.LockFile, e.now())
	var locked *runner.ErrLocked
	if errors.As(err, &locked) {
		fmt.Fprintf(e.Stdout, "skipped: %v\n", locked)
		record(runner.AttemptSkipped, locked.Error())
		return nil
	}
	if err != nil {
		record(runner.AttemptFailed, err.Error())
		return err
	}
	defer lock.Release()

	secret, err := secrets.Read(p.HubRunnerSecretFile)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			err = fmt.Errorf("the Hub-Runner secret does not exist yet; run `squad init` (and start the Hub with `squad hub serve`)")
		}
		record(runner.AttemptFailed, err.Error())
		return err
	}
	hubc, err := runner.NewHubClient(host.Hub.RunnerListen, secret, nil)
	if err != nil {
		record(runner.AttemptFailed, err.Error())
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
		StartedBy: trigger,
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
		record(runner.AttemptSkipped, res.Skipped)
		return nil
	}
	if err != nil {
		record(runner.AttemptFailed, err.Error())
		return err
	}
	record(runner.AttemptFinished, "")
	return nil
}
