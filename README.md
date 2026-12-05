# Software Engineering Agentic Squad

A squad of AI agents that runs on your own machine, watches your project board and GitHub repositories, and carries work from a rough feature request through to a reviewed pull request. A human decides when work is ready and a human does every merge.

> **Status: design phase. There is no code yet.** This README describes the system as designed so far. Everything here comes from the design session recorded in [`CONTEXT.md`](CONTEXT.md), [`docs/adr/`](docs/adr/) and [`ROADMAP.md`](ROADMAP.md). Items marked *unverified* are assumptions that the first milestone must confirm.

## What it does

You run a configuration script once. After that, a scheduled job on your machine checks your boards and repositories, and a set of agents does the work:

1. A **PM** agent looks at new cards in **To Do**. It handles small cards itself, or creates child tickets for a **Product Owner** (and, from M2, an **Architect**), and splits work across repos.
2. A **Product Owner** agent refines a ticket by asking questions on the card and writing acceptance criteria.
3. A human drags the card to **Ready**. Agents never do this.
4. **Implementation** agents (one per language) pick up Ready cards, work in an isolated git worktree and open a pull request.
5. **Reviewer** agents (one per language) review the PR. Implementation and Reviewer iterate through PR comments until the conversations are resolved.
6. From M2, a **QA** agent validates the work twice, and the **Architect** decides go/no-go on review requests.
7. A human merges. The card moves to **Done**.

A central **Hub** (a web UI on your local network) shows agent activity, token and cost usage, and configuration.

## How it works

### Two parts on one machine

| Part | Role |
|------|------|
| **Runner** | Runs on a schedule. Fetches new input from boards and repos, triages it, and launches every agent run. Holds all external credentials. A stateless client of the Hub's API. |
| **Hub** | A web server and UI, reachable only on the local network. Owns the only database (users, config, run history, costs). It never launches or directs agents. |

The Hub and Runner **always run on the same machine**. The Hub has two listeners: the UI on the LAN (TLS, login), and an API for the Runner bound to `127.0.0.1` only.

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

- **Needs Human** is a column. Any agent that hits a limit (3 implementation/review rounds on one PR, 3 abandoned runs on a ticket, budget exceeded, unresolved disagreement) comments why it stopped and what decision it needs. Agents ignore the card until a human removes it.
- **Waiting-for-reply** is derived: an agent asked a question and a human comment has not followed yet.
- **Abandoned runs** (laptop slept, process died) are detected by heartbeat timeout, and the ticket becomes eligible again.
- The **Sweep lock** and per-ticket claims are leases in the Hub's database.

### Agents

| Agent | Job | Default model tier |
|-------|-----|--------------------|
| PM | Triage Run (route new input) and Card Run (refine, split or delegate To Do cards) | small / mid |
| Product Owner | Refine tickets, write acceptance criteria | mid |
| Architect (M2) | Keep repo documentation in view, judge solutions, decide go/no-go on review comments | mid / top |
| Implementation (per language) | Write code, open PRs, respond to review | top |
| Reviewer (per language) | Review PRs, defaulting to a different AI platform than the implementer when possible | top |
| QA (M2) | Round 1: tests from acceptance criteria. Round 2: run the repo's tests against the PR branch. | mid |

Implementation and Reviewer agents are **separate per language**, each with a prompt written in that language's vocabulary. v1 languages: **Go, Python, JavaScript** (covering Node.js, TypeScript, React and SvelteKit), **Rust, Java, C++, C#, OpenTofu**. OpenTofu agents may only run `fmt`, `validate` and `plan`, never `apply`.

Models are chosen by tier (small, mid, top) and mapped to concrete models by each platform adapter. Operators can override per agent.

### AI platforms

Supported platforms: **Claude, Cursor, Codex, Gemini**. Each has a **Platform Adapter** (launch headless, login check, usage data, permission flags). Milestone 1 ships Claude and Cursor; Codex and Gemini follow.

### Boards

Each board tool has a **Board Adapter**. Milestone 1 supports **GitHub Projects (v2)** only. JIRA (linking by ticket ID in branch and PR names) and Trello (linking by tag or text in the card body) come later.

### Review loop on a PR

| PR state | Who runs |
|----------|----------|
| Open, no review yet | Reviewer for the repo's language |
| Latest review asks for changes | Implementation agent for that language |
| Latest comment is from a human | Implementation agent, which must reply first |
| Approved, CI green, conversations resolved | Nobody. A human merges. |
| Merged | The Runner moves the card to Done |

From M2, review requests and human comments go to the **Architect** first, who decides go or no-go. A no-go on an agent's comment is resolved with an explanation. On a **human's** comment the Architect replies and leaves the thread open, so agents alone can never satisfy the merge gate.

## Safety model

- **Humans merge.** Agents may create branches, push to feature branches, open PRs, comment and move cards. They never merge, never push to the default branch, never force-push and never touch repos that are not monitored. This is enforced by a scoped token and **branch protection** (including *require conversation resolution*), not by prompts.
- **New repos are gated.** A repo is `pending` until the pre-flight confirms the token can reach it and the default branch is protected. Where protection cannot be verified, the repo stays blocked unless the user explicitly acknowledges the risk on the host.
- **Ticket and PR text is untrusted input.** Each run is launched with the platform's file and tool restrictions and a scrubbed environment. Secrets live outside any worktree. Pre-flight reports each platform's sandbox strength (strong, partial or none).
- **Secrets stay on the host.** Board and GitHub credentials live in your `gh` login or a `0600` file that only the Runner reads. The Hub never stores them and only shows their status.
- **Hub access.** Local network only, with TLS (self-signed by default), a user table (argon2id or bcrypt, rate-limited login) and two roles: `viewer` and `operator`. Users are created only by a CLI on the host. Operators can edit schedule, enabled agents, concurrency, budgets, monitored repos, mappings and models. Anything the Runner executes on the host (`setup_command`, `test_command`, executable paths, hooks, prompt overrides) is **host-only**, so a stolen login cannot become code execution.
- **New-repo, merge and sandbox decisions** are in [ADR 0002](docs/adr/0002-humans-merge-enforced-by-credentials.md), [0003](docs/adr/0003-hub-edits-config-but-not-commands.md) and [0006](docs/adr/0006-agent-runs-restricted-by-platform-flags.md).

## Configuration script

`squad init` asks for five things:

1. Which AI platforms you have. It verifies each CLI is installed, logged in and responds to a real call.
2. Which GitHub repos to monitor (can be skipped for now). Each declares its language, `setup_command` and `test_command`.
3. Which agents to start with. Presets: **Solo dev** (default: Implementation and Reviewer), **Delivery team** (adds QA), **Full squad**. Dependencies are enforced and a cost warning is shown.
4. How often to check. Default **30 minutes**, minimum 2.
5. Which board tool you use (GitHub Projects first).

It then writes the config, generates the secrets and a self-signed certificate, creates or maps the board columns, and installs the schedule as an OS-native job (`launchd` on macOS, a `systemd` timer on Linux, `cron` as fallback). The Hub's config page can switch the schedule on and off, which removes or reinstalls only that one scheduled job. A `squad doctor` command reruns the same checks.

## Cost tracking

- **Tokens** are the primary unit, per run, agent, ticket, repo and provider.
- **USD** is computed from an editable price table and labelled *estimated*. For subscription logins it is shown as an API-equivalent figure, tagged as not a real charge.
- Runs whose CLI reports nothing are recorded as **unmeasured** and shown as their own bucket so totals are never silently understated.
- A **budget guard** caps tokens per day and per ticket.

What each CLI actually reports is *unverified* and is the first thing the M1 spike checks.

## Technology

One **Go** binary with subcommands (config script, sweep, Hub server, user management), an embedded server-rendered UI and SQLite (a pure-Go driver, no cgo). It is designed to run on modest hardware, including a **Raspberry Pi 4 (4GB or more)** with an SSD: concurrency is configurable, transcripts are files with retention, and the database stays small. Heavy build and test workloads are better on a stronger machine. See [ADR 0005](docs/adr/0005-go-single-binary.md).

## Roadmap

| Milestone | Scope |
|-----------|-------|
| **M1: Core loop** | GitHub Projects only. Claude and Cursor. PM, Product Owner, and Implementation + Reviewer for Go and Python. `squad init`, `squad sweep`, Run Ledger, Needs Human, PR Trail, parent/child tickets, minimal Hub (login, run list, tokens and cost). Human-only merges. |
| **M2** | QA rounds 1 and 2, Architect gate, remaining languages, Codex and Gemini adapters, Hub config editing and schedule switch. Discuss automated merges. |
| **M3** | JIRA and Trello adapters. |

The first task of M1 is a **spike**: run Claude and Cursor headless and record their output format, usage reporting, permission flags and sandbox strength. The GitHub Projects token scopes also need verifying. Deferred items are listed in [`ROADMAP.md`](ROADMAP.md).

## Repository guide

| File | Purpose |
|------|---------|
| [`CONTEXT.md`](CONTEXT.md) | Glossary of the project's terms |
| [`docs/adr/`](docs/adr/) | Architecture decision records (0001 to 0006) |
| [`ROADMAP.md`](ROADMAP.md) | Decisions made, deferred items, milestones and open questions |
