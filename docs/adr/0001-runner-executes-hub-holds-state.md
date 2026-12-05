# Runner executes everything; the Hub holds all state behind an API

The Runner schedules Sweeps, invokes AI CLIs headlessly and holds the Board and GitHub credentials; the Hub never launches or directs Agents. The Hub owns the only database (users, config, Run Ledger, events, costs) and the Runner is a stateless client of its API: it fetches config, asks to start a Run, sends heartbeats and reports results. The state of the work itself lives on the Board and in pull requests (Agents record every action in the PR Trail so a fresh Run can rebuild context); the Ledger holds only execution state, with heartbeats, abandoned-Run detection, a single-Sweep lock (a local lock file) and a retry cap that flags a Ticket for a human. We rejected a server-orchestrated design and a Runner-owned state machine because they add a control plane and a second source of truth that drifts when humans edit the Board by hand, and we rejected a separate Runner-side database because, once the Runner calls the Hub directly, replicating events and reconciling two stores added complexity for no benefit.

## Consequences

- If the Hub is unreachable, a Sweep fails its pre-flight check and does nothing; no work is lost because the Board and PRs hold the real state. Runs already in flight finish, retry reporting briefly, and are otherwise recovered by heartbeat timeout.
- Runs are stateless and isolated (headless CLI, git worktree per Ticket); idle Sweeps cost no tokens because "new" is derived from Board, PRs and Ledger by deterministic code before any LLM Run starts.
- The design must run on modest hardware (e.g. Raspberry Pi 4, 4GB+): concurrency is configurable, transcripts live in files with retention, and the database stays small.
- The Sweep lock and per-Ticket claims are leases in the Hub's database, with expiry renewed by heartbeats; a local lock file is only a cheap pre-check so an overlapping `squad sweep` exits without a network call. This also keeps a second Runner possible later.
