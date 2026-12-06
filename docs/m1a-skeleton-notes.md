# M1a skeleton: implementation notes

Things the skeleton decided that the design documents leave open. Nothing here
changes a design decision.

## `squad init`

- On a terminal it is a seven-step wizard: each step explains what is needed and checks the
  answer at once, and nothing is changed until a final confirmation. Without a terminal it
  refuses to run unless `--non-interactive` (or `--token-stdin`) is given; that form takes
  every answer from flags and fails on the first problem. Both share the same checks and
  the same apply step.
- Re-runnable. It checks everything first (AI platform logins, the GitHub token
  and its scopes, read access to the Board, each repo and its protection), and
  only then changes anything. The OS schedule is installed last, so a machine
  that fails a check never starts running Sweeps. There is no dry-run flag.
- **The GitHub token** (decision 41) is read from a hidden prompt (the wizard
  re-asks up to three times), or from the first line of stdin with `--token-stdin`. There is no `--token` flag, so it
  never appears in argv. It is validated (classic token, `repo` and `project`
  scopes, Projects read on the configured Board) before it is stored, and a bad
  replacement never overwrites a good token. It is stored in
  `$SQUAD_HOME/secrets/`, mode 0600, and is never printed, logged or sent to the
  Hub. Running without `--replace-token` reuses the stored token.
- In the wizard each question suggests the current answer; with flags, one that is not
  given keeps the current value. Either way a re-run changes only what differs. `--repos` and `--agents` replace the whole list.
- Missing mandatory Board columns are added with every existing option id
  resent (the Projects v2 wipe hazard). GitHub's default `Todo` column stands
  in for the To Do Stage; no second column is created.
- A repo whose protection cannot be verified (a free private repo) fails the
  check unless it is named in `--ack-unprotected`. That acknowledgement is stored in the
  host config only, never in the Hub.
- The schedule is a launchd agent on macOS, a systemd user timer on Linux, with
  cron as the fallback. Linux and Raspberry Pi are untested (roadmap decision 40).
  The cron fallback refuses to overwrite a crontab it cannot read.
- The Hub configuration is written as a new version authored by `host`, and only
  when it differs from the active one.

## `squad sweep`

- Pre-flight and fetch only. It makes no LLM call and writes nothing to GitHub;
  the tests count GitHub mutations and require zero.
- The local lock file is checked before any network call. An overlapping Sweep
  prints `skipped` and exits 0.
- The summary and events hold counts only, never Ticket or PR text.
- The last valid configuration is cached under `$SQUAD_HOME/run/` and used if
  the Hub's active configuration fails validation.

## For the Run adapters (not built yet)

`config.Paths.ProtectedPaths()` returns the directory that must be on every
Run's deny-read list. It holds the GitHub token, the Hub-Runner secret and the
Hub database, so worktrees must live outside it.
