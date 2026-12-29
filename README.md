# Software Engineering Agentic Squad

A squad of AI agents that runs on your own machine, watches your project board and GitHub repositories, and carries work from a rough feature request through to a reviewed pull request. A human decides when work is ready and a human does every merge.

> **Status: early skeleton.** This README mostly describes the system as designed. What runs today is the Hub, `squad user`, `squad init` and `squad sweep`, where a Sweep does pre-flight and fetch, and then, only for Agents an Operator has enabled in the Hub (`implementation-go`, `reviewer`), reviews and revises open squad PRs on Claude. Nothing creates a first PR from a Board Ticket yet. The [Usage](#usage) table says which commands exist. The design lives in [`CONTEXT.md`](CONTEXT.md) (glossary) and [`docs/adr/`](docs/adr/) (decisions). What the Claude and Cursor CLIs and GitHub Projects v2 actually do was checked in a spike: see [`docs/spike/m1a-findings.md`](docs/spike/m1a-findings.md). Codex and Gemini have not been checked.

## Install

The install script downloads the latest GitHub release for the machine it runs on. Releases are published for these systems:

| System | Architectures |
|--------|----------------|
| macOS | Apple silicon (`arm64`) and Intel (`amd64`) |
| Linux | x64 (`amd64`) and `arm64`, including a Raspberry Pi 4 on a 64-bit system |

The script needs `curl`. It uses `curl` again to download the archive.

### macOS

Apple silicon and Intel:

```sh
curl -fsSL https://raw.githubusercontent.com/weblogiko/software-engineering-agentic-squad/main/install.sh | sh
squad version
```

### Linux

x64, arm64, and a Raspberry Pi 4:

```sh
curl -fsSL https://raw.githubusercontent.com/weblogiko/software-engineering-agentic-squad/main/install.sh | sh
squad version
```

### Download the script, then run it

On macOS or Linux, save the script and run it:

```sh
curl -fsSL -o install.sh https://raw.githubusercontent.com/weblogiko/software-engineering-agentic-squad/main/install.sh
sh install.sh
```

`wget` fetches the same script:

```sh
wget -qO install.sh https://raw.githubusercontent.com/weblogiko/software-engineering-agentic-squad/main/install.sh
sh install.sh
```

`squad version` prints the release it installed. The binary goes in `$GOBIN` if that is set, otherwise `$(go env GOPATH)/bin` when Go is installed, otherwise `~/go/bin`. If that folder is not already on your `PATH`, the script adds it to your shell startup file. Open a new terminal, then run `squad`. Run the script again to update. What an update does to a scheduled Sweep, and how to pin a version, is under [Install details](#install-details).

## What it does

You run a configuration script once. After that, a scheduled job on your machine checks your boards and repositories, and a set of agents does the work:

1. A **PM** agent looks at new cards in **To Do**. It handles small cards itself, or creates child tickets for a **Product Owner** or an **Architect**, and splits work across repos.
2. A **Product Owner** agent refines a ticket by asking questions on the card and writing acceptance criteria.
3. A human drags the card to **Ready**. Agents never do this.
4. **Implementation** agents (one per language) pick up Ready cards, work in an isolated git worktree and open a pull request.
5. **Reviewer** agents (one per language) review the PR. Implementation and Reviewer iterate through PR comments until the conversations are resolved. The **Architect** decides go or no-go on review requests.
6. A **QA** agent validates the work twice: once from the acceptance criteria, and once against the PR branch.
7. A human merges. The card moves to **Done**. A parent the PM parked in **In Progress** (or **Planned**) is handed back to the PM once every child card is in **Done**.

A central **Hub** (a web UI on your local network) shows agent activity, token and cost usage, health checks and configuration.

## How it works

### Two parts on one machine

| Part | Role |
|------|------|
| **Runner** | Runs on a schedule. Fetches new input from boards and repos, triages it, and launches every agent run. Holds all external credentials. A stateless client of the Hub's API. |
| **Hub** | A web server and UI, reachable only on the local network. Owns the only database (users, config, run history, costs). It never launches or directs agents. |

The Hub and Runner always run on the same machine. The Hub has two listeners: the UI on the LAN (TLS, login), and an API for the Runner bound to `127.0.0.1` only. See [`docs/hub-api.md`](docs/hub-api.md).

### A Sweep

Each scheduled tick runs a **Sweep**:

1. **Pre-flight:** check the Hub is reachable, each AI CLI is logged in and responding, and board and GitHub credentials work. If anything fails, report it and stop.
2. **Fetch** new input with deterministic code, from the board, the pull requests and the run history. If nothing is new, the Sweep ends and spends **zero tokens**.
3. **Triage:** obvious routing (stage, language, who commented last) is computed by code. For anything the rules cannot classify, the PM runs a **Triage Run** and returns a **Dispatch Plan**.
4. **Validate and launch:** the Runner checks the plan (agent enabled, ticket not flagged for a human, repo monitored, budget available) and launches each **Run** as a separate headless CLI process, within the configured concurrency limit.

Agents never spawn other agents. When one needs another's work (for example, the PM needing the Product Owner) it creates a **child ticket** with a Role field, and the next Sweep dispatches it.

### State lives on the board and in the PRs

The state of the work is the **board** and the **pull requests**. The Hub's **Run Ledger** only tracks execution: which runs are active, heartbeats, history and retry counts. Runs are stateless and isolated: a fresh headless CLI process in a git worktree per ticket.

Because runs are stateless, every agent must comment on the PR for every action, including agreeing and why, and asking questions. This **PR Trail** is the context a fresh run reads. Comments start with a machine-readable header (agent, language, run ID, round number, last human comment seen) so routing can read the trail without an LLM.

### Pipeline stages (GitHub Projects columns)

The stages are fixed by the system. Mandatory columns: **To Do, Refining, Ready, In Progress, In Review, Needs Human, Done**. Optional columns, added when the matching agent is enabled: **Planned**, **In QA**. Other columns in your Project are ignored. The config script offers to create missing columns, or map your existing ones.

### Failure handling

- **Needs Human** is a column. The PM reads every card still in **To Do** on each Sweep; earlier failed or abandoned PM runs do not stop that read. When a PM run fails, the card moves to **Needs Human** and the Ticket gets a comment with the error and the end of the transcript. A Sweep that sees a card in **Needs Human** closes that Ticket's failure streak, so the next Run after it leaves the column starts at attempt 1. Other limits still stop work: 3 implementation/review rounds on one PR, the retry cap on agents other than the PM, a budget, an unresolved disagreement. When the retry cap is reached, the Runner moves the card to **Needs Human** and comments on the Ticket with the reason. The comment says why it stopped and what a human needs to decide. Agents ignore the card until a human removes it.
- **Waiting-for-reply** is derived: an agent asked a question and a human comment has not followed yet.
- **Abandoned runs** (laptop slept, process died) are detected by heartbeat timeout, and the ticket becomes eligible again.
- The **Sweep lock** and per-ticket claims are leases in the Hub's database.

### Agents

| Agent | Job | Default model tier |
|-------|-----|--------------------|
| PM | Triage Run (route new input) and Card Run (refine, split or delegate To Do cards) | small / mid |
| Product Owner | Refine tickets, write acceptance criteria | mid |
| Architect | Keep repo documentation in view, judge solutions, decide go/no-go on review comments | mid / top |
| Implementation (per language) | Write code, open PRs, respond to review | top |
| Reviewer (per language) | Review PRs, defaulting to a different AI platform than the implementer when possible | top |
| QA | Round 1: tests from acceptance criteria. Round 2: run the repo's tests against the PR branch. | mid |

Implementation and Reviewer agents are **separate per language**, each with a prompt written in that language's vocabulary. Languages: **Go, Python, JavaScript** (covering Node.js, TypeScript, React and SvelteKit), **Rust, Java, C++, C#, OpenTofu**. OpenTofu agents may only run `fmt`, `validate` and `plan`, never `apply`.

Models are chosen by tier (small, mid, top) and mapped to concrete models by each platform adapter. Operators can override per agent.

Prompts are checked with `squad eval`: fixed tasks on fixture repos with mechanical pass criteria, a generic-prompt baseline to test whether language-specific prompts help, and planted-defect PRs to measure how many problems a Reviewer catches and how many false alarms it raises.

### AI platforms

**Claude and Grok** are what `squad init` offers today, each through a **Platform Adapter** (launch headless, login check, usage data, permission flags). Nothing outside an adapter refers to a specific CLI. Cursor, Codex and Gemini are not wired up yet.

### Boards

Each board tool has a **Board Adapter** that maps the fixed stages and the ticket-to-repo and ticket-to-PR links onto the tool's own primitives: **GitHub Projects (v2)**, **JIRA** (linking by ticket ID in branch and PR names) and **Trello** (linking by tag or text in the card body).

### Review loop on a PR

| PR state | Who runs |
|----------|----------|
| Open, no review yet | Reviewer for the repo's language |
| Latest review asks for changes | Architect decides go or no-go, then the Implementation agent |
| Latest comment is from a human | Architect, then the Implementation agent, which must reply first |
| Approved, CI green, conversations resolved | Nobody. A human merges. |
| Merged | The Runner moves the card to Done |

A no-go on an agent's comment is resolved with an explanation. On a **human's** comment the Architect replies and leaves the thread open, so agents alone can never satisfy the merge gate. Branch protection requires every conversation to be resolved before merging.

## Safety model

- **Humans merge.** Agents may create branches, push to feature branches, open PRs, comment and move cards. They never merge, never push to the default branch, never force-push and never touch repos that are not monitored. This is enforced by a scoped token and **branch protection**, not by prompts.
- **New repos are gated.** A repo is `pending` until the pre-flight confirms the token can reach it and the default branch is protected. Where protection cannot be verified, the repo stays blocked unless the user explicitly acknowledges the risk on the host.
- **Ticket and PR text is untrusted input.** Each run is launched with the platform's file and tool restrictions and a scrubbed environment. Cursor is only treated as strongly restricted under a Runner-owned config, and only on macOS so far; Linux and Raspberry Pi are untested. Secrets live outside any worktree. Pre-flight reports each platform's sandbox strength (strong, partial or none). The Hub renders ticket, PR and log text as escaped plain text only.
- **Secrets stay on the host.** The GitHub token is a classic token with the `repo` and `project` scopes. `squad init` asks for it, checks it and stores it in a `0600` file that only the Runner reads. It is never put in a command line, a log, the Hub or any agent's environment, and every Run's deny-read list covers it. The Hub never stores it and only shows its status. The Runner performs every GitHub and board write, so sandboxed agents have no network and no token.
- **Hub access.** Local network only, with TLS (self-signed by default), a user table (argon2id or bcrypt, rate-limited login) and two roles: `viewer` and `operator`. Users are created only by a CLI on the host. Operators can edit schedule, enabled agents, concurrency, budgets, monitored repos, mappings and models. Anything the Runner executes on the host (`setup_command`, `test_command`, executable paths, hooks, prompt overrides) is **host-only**, so a stolen login cannot become code execution.

The reasoning is in [ADR 0002](docs/adr/0002-humans-merge-enforced-by-credentials.md), [0003](docs/adr/0003-hub-edits-config-but-not-commands.md) and [0006](docs/adr/0006-agent-runs-restricted-by-platform-flags.md).

## Cost tracking

- **Tokens** are the primary unit, per run, agent, ticket, repo and provider.
- **USD** is computed from an editable price table and labelled *estimated*. For subscription logins it is shown as an API-equivalent figure, tagged as not a real charge.
- Runs whose CLI reports nothing are recorded as **unmeasured** and shown as their own bucket so totals are never silently understated.
- A **budget guard** caps tokens per day and per ticket.

## Usage

One binary, `squad`. Only the first eight commands exist so far; the rest are the intended interface.

| Command | Purpose | Exists |
|---------|---------|--------|
| `squad init` | Configuration script. Safe to re-run. | yes |
| `squad sweep` | Run one Sweep: pre-flight, fetch, then review or revise open squad PRs for enabled Agents. Normally invoked by the scheduler. | yes |
| `squad status` | Show when the last Sweep ran, whether it was manual or scheduled, whether the schedule is on and working, and a short Needs Human list. Reads the Hub database on this machine, so it works when `squad hub serve` is stopped. | yes |
| `squad hub serve` | Run the Hub server. | yes |
| `squad user add\|passwd\|role\|remove\|list` | Manage Hub users (host only). | yes |
| `squad config platform` | Show or switch the one AI platform this machine launches. Host only. | yes |
| `squad config timeout` | Show or set how long one agent may run (`6h`, `90m`, `1h30m`, or whole minutes). Host only. Default 6 hours. | yes |
| `squad uninstall` | Guided removal: the scheduled job, the `squad` binary and, if you choose, the squad home (config, Hub database, logs, secrets). | yes |
| `squad version` | Print the version. | yes |
| `squad doctor` | Re-run the pre-flight checks. | not yet |
| `squad eval` | Evaluate agent prompts against fixture repos. | not yet |

`squad init` is a guided setup. Run it in a terminal and it asks, one question at a time, explaining what it needs and checking each answer straight away. Closed choices are lists you move through with the arrow keys; free-text answers are typed. On a list, `b` goes back and `q` quits. On a typed question, type `back` or `quit`:

1. **AI tool**: which one of Claude or Grok the Squad should launch. The step lists the available providers (`claude`, `grok`) and accepts one. It checks that one is installed and logged in, and tells you how to fix it if not. For Grok it uses the `agent` launcher (`~/.local/bin/agent`, which the installer links to `~/.grok/bin/agent-host`). It asks for a path only when that launcher is not there. To switch later, run `squad config platform claude` or `squad config platform grok`. That command checks the tool the same way and writes the host config only when the check passes. `squad init` still accepts one platform if you run the whole setup again.
2. **GitHub token**: a classic token with the `repo` and `project` scopes. It shows where to create one, hides what you type, checks it, and stores it in a `0600` file.
3. **Project board**: the GitHub Project as `owner/number`, read off its URL. It shows which columns it will add.
4. **Repositories**: each as `owner/name`, with its main language. It checks your token can push and that the default branch is protected. If GitHub can't say (a free private repo), it explains the risk and asks whether you accept it on this machine.
5. **Agents**: a preset (none yet, Solo dev, Delivery team, Full squad).
6. **How often to check**: default **30 minutes**, minimum 2. This is how often a Sweep starts.
7. **How long one agent may run**: default **6 hours**, from 1 minute to 24 hours. An implementation that builds and tests can need hours. Change it later with `squad config timeout 6h`.
8. **Review**: a summary of everything, then one confirmation.

Nothing is changed on your machine or on GitHub until you confirm, so you can quit at any question to stop with nothing changed, or go back to the previous step with your answers kept. Ctrl-C also stops. After you confirm, it adds any missing board columns, writes the Hub configuration and the host config, generates the Hub-Runner secret, and installs the schedule last (`launchd` on macOS, a `systemd` timer on Linux, `cron` as fallback). It is **idempotent**: run it again and each question suggests your current answer, only what differs is changed, and it never duplicates a job or column. It never deletes anything. There is no dry-run flag. The Hub creates its self-signed certificate the first time you run `squad hub serve`.

For scripts there is a non-interactive form: `squad init --non-interactive --token-stdin` with `--platforms` (`claude` or `grok`, one of them), `--grok-path`, `--board`, `--update-board`, `--repos`, `--agents`, `--interval`, `--run-timeout` (`6h`, `90m`, `1h30m`, or a whole number of minutes) and `--ack-unprotected` (see `squad init --help`). It runs the same checks and stops at the first failure. `--board` sets the single Board. Once the config stores several Boards, `--update-board owner/number` adds or updates that one Board and leaves the others in place, and `--repos` then replaces that Board's repos. There is no flag that takes the token itself, so it never appears in a command line.


### Install details

The commands for each system are in [Install](#install).

The script downloads the latest GitHub release and installs `squad` into the Go bin folder: `$GOBIN` if it is set, otherwise `$(go env GOPATH)/bin` when Go is installed, otherwise `~/go/bin`. If that folder is not already on your `PATH`, the script adds it to your shell startup file (`~/.zshenv` for zsh, `~/.bashrc` for bash, the fish config for fish). Open a new terminal, then run `squad`.

Run the script again to update. It replaces the binary a scheduled Sweep runs, any other `squad` binary already in the Go bin folder or on `PATH`, and any other file shipped beside `squad` in the release archive. `~/.squad` and the schedule are left as they are. If that scheduled binary cannot be replaced, the install stops instead of leaving the Sweep on the old file. A Sweep that is already running finishes on the copy it started with. `--dir` writes only that directory, so a trial install does not touch the binary the Sweep runs.

`sh install.sh --version v1.2.3` installs that release. `--dir DIR` writes `DIR/squad`.

Installing a release does not need Go. The script follows the latest release that is not a draft and not a prerelease, so a tag such as `v1.2.3-rc.1` is skipped.

Versions are git tags. Pushing `v1.2.3` on a commit that contains [`.github/workflows/release.yml`](.github/workflows/release.yml) builds `squad_1.2.3_<os>_<arch>.tar.gz` for macOS and Linux, on amd64 and arm64, and publishes them with `checksums.txt`. `squad version` prints `1.2.3`.

### Build from source

Building from source needs [Go](https://go.dev/dl/) (the version in `go.mod` or newer). From the repository root:

```sh
go build -o ~/.local/bin/squad ./cmd/squad     # make sure ~/.local/bin is on your PATH
squad version                                  # check it works
```

Or install it into Go's own bin folder (`$(go env GOPATH)/bin`, usually `~/go/bin`, which must be on your `PATH`):

```sh
go install ./cmd/squad
```

To try it without installing anything, run it straight from the source: `go run ./cmd/squad init`. A binary you built yourself stays on that commit until you rebuild it or run the installer.

A typical first run:

```sh
squad init                      # the guided setup
squad user add <name>           # create a Hub login
squad hub serve                 # start the Hub; the schedule runs `squad sweep`
squad status                    # last Sweep, schedule, and Needs Human
```

After upgrading the `squad` binary, re-run `squad init` so the scheduled job records Sweeps as scheduled, and restart `squad hub serve` so the Hub stores that trigger. A Sweep still starts against a Hub process that has not been restarted yet; until that restart the trigger is stored as `unknown`.

State lives in `$SQUAD_HOME` (default `~/.squad`).

To undo `squad init`, run `squad uninstall`. On a terminal it is a short wizard, with back and quit at every question and nothing changed until you confirm: it first asks whether to keep the data in `~/.squad` (config, Hub database, logs and secrets) or remove it, then whether to remove the scheduled job (`launchd`, `systemd` or the `cron` block, only what squad added), and whether to delete the `squad` binary, wherever you installed it, for example `~/go/bin`. Keeping the job keeps the binary too, because the job runs it. A folder that does not look like a squad home is never deleted. Stop `squad hub serve` first. Nothing on GitHub is changed: the board columns `init` added stay. For scripts, `squad uninstall --yes` removes the job and the binary and keeps the data; add `--purge` to delete the data, or `--keep-binary` to keep the binary.

Once running, open the Hub in a browser on your network. It is designed to have the pages **Needs Human** (the landing page), **Activity**, **Costs**, **Health** and **Config**; today it has the login and the Runner API. Operators can **pause** the squad from the Hub, which takes effect at the next Sweep and does not stop runs already in flight.

## Technology and requirements

One **Go** binary with subcommands, an embedded server-rendered UI and SQLite (a pure-Go driver, no cgo). It targets macOS and Linux on arm64 and x64, including a **Raspberry Pi 4 (4GB or more)** with an SSD: concurrency is configurable, transcripts are files with retention, and the database stays small. Heavy build and test workloads are better on a stronger machine. See [ADR 0005](docs/adr/0005-go-single-binary.md).

You need at least one supported AI CLI, logged in, and a classic GitHub token with the `repo` and `project` scopes that can reach the repos you want monitored. Installing a release does not need Go. Building from source needs the Go version in `go.mod` or newer.

## Contributing

The design is settled for the first milestone, so the most useful contributions are about the design and its gaps. To build and test:

```sh
go vet ./...
go test -race ./...
```

Tests use fakes for GitHub, the Hub and the AI CLIs, so they need no network and no logins.

- **Read first:** [`CONTEXT.md`](CONTEXT.md) defines the project's vocabulary (Runner, Hub, Sweep, Run, PR Trail, Stack and so on). Use those terms, and avoid the ones listed under `_Avoid_`.
- **Decisions** that are hard to reverse, surprising without context, and the result of a real trade-off are recorded as short ADRs in [`docs/adr/`](docs/adr/), numbered sequentially. To change one, add a new ADR that supersedes it.
- **Workflow:** work on a feature branch and open a pull request against `main`. Do not push to `main` directly. The project's own rule applies to contributors too: a human reviews and merges.
- **Security:** anything that widens what agents or the Hub may do (merging, host access, secrets, network exposure) needs an ADR and should be discussed before it is implemented.

## Repository guide

| File | Purpose |
|------|---------|
| [`CONTEXT.md`](CONTEXT.md) | Glossary of the project's terms |
| [`docs/adr/`](docs/adr/) | Architecture decision records |
| [`docs/hub-api.md`](docs/hub-api.md) | The Hub's Runner-facing API and tables |
| [`docs/spike/m1a-findings.md`](docs/spike/m1a-findings.md) | What the Claude and Cursor CLIs and GitHub Projects v2 actually do |
| [`docs/m1a-skeleton-notes.md`](docs/m1a-skeleton-notes.md) | Details the skeleton settled |
| `cmd/squad`, `internal/` | The `squad` binary and its packages |
| [`install.sh`](install.sh) | Downloads the latest release into the Go bin folder, or replaces the squad binary a scheduled Sweep already runs and any other squad binary already installed |
| [`.goreleaser.yaml`](.goreleaser.yaml), [`.github/workflows/release.yml`](.github/workflows/release.yml) | Builds the release archives when a `v*` tag is pushed |
