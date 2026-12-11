# Roadmap and Progress

Tracks the design process and build milestones. Vocabulary lives in `CONTEXT.md`; decisions live in `docs/adr/`. Update this file whenever a milestone, decision or open question changes.

## Status

Phase: **design (grilling session)**. No code yet.

## Decisions made

| # | Decision | Where recorded |
|---|----------|----------------|
| 1 | Runner executes everything locally and is a stateless client of the Hub API; Hub never runs Agents and owns the only database | ADR 0001 |
| 2 | Work state lives on the Board and in PRs; Run Ledger tracks execution | ADR 0001, `CONTEXT.md` |
| 3 | Fixed pipeline Stages, mapped onto each Board (label fallback) | `CONTEXT.md` (Stage) |
| 4 | Runs are stateless headless CLI calls, one git worktree per Ticket; PR Trail carries context | `CONTEXT.md` (PR Trail) |
| 5 | "New" is derived from Board + PRs + Run Ledger, not a watermark; idle Sweeps cost no tokens | `CONTEXT.md` (Run Ledger) |
| 6 | Run Ledger in the Hub's database: heartbeats, abandoned-Run detection, single-Sweep lock (lease, see 26), retry cap | ADR 0001 |
| 7 | Humans merge; enforced by scoped tokens and branch protection | ADR 0002 |
| 8 | Cost: tokens primary, estimated USD from editable price table, "unmeasured" bucket, budget guard | to record in an ADR when built |
| 9 | Hub is LAN-only config authority; command-bearing config is host-only | ADR 0003 |
| 10 | PM assigns repo per child Ticket; parent/child links and blocked-by; per-Board linking via Board Adapter | `CONTEXT.md` (Board Adapter) |
| 11 | QA v1 is static + the repo's own tests; boot-the-app and preview testing deferred | this file |
| 12 | Presets (Solo dev default, Delivery team, Full squad) with dependency checks and cost warning | this file |
| 13 | Separate Implementation and Reviewer Agents per Stack | `CONTEXT.md` (Agent, Stack) |
| 14 | v1 Stacks: Go, Python, JavaScript (Node.js/TypeScript/React/SvelteKit), Rust, Java, C++, C#, OpenTofu (plan-only) | `CONTEXT.md` (Stack) |
| 15 | Single `needs-human` flag with explanatory comment; lighter `waiting-for-reply` | `CONTEXT.md` |
| 16 | PM (Triage Run) emits a validated Dispatch Plan; Runner launches every Run | ADR 0004 |
| 17 | One Go binary, embedded server-rendered UI | ADR 0005 |
| 18 | OS-native scheduling (launchd/systemd, cron fallback) with pre-flight check each Sweep; Hub on/off switch removes only the schedule unit | ADR 0003 |
| 19 | New repos are `pending` until access and branch protection are verified | ADR 0002 |
| 20 | Target hardware includes Raspberry Pi 4 (4GB+): configurable concurrency, log retention | ADR 0001 |
| 21 | Supported AI platforms: Claude, Codex, Gemini, Cursor; M1 ships Claude and Cursor, behind a Platform Adapter | `CONTEXT.md` |
| 22 | M1 Stacks: Go and Python (4 language Agents) | this file |
| 23 | GitHub Board uses GitHub Projects (v2) Status columns for Stages, not labels; mandatory columns: To Do, Ready, In Progress, In Review, Needs Human, Done; optional: Refining, Planned, In QA; other columns ignored; config script offers to create missing ones | this file |
| 24 | PM owns To Do cards (handle itself, or create child Tickets for PO/Architect); a human alone moves cards to Ready; Architect moves to M2; mandatory columns add Refining | this file |
| 25 | Agents "spawn" others only by creating child Tickets with a Role field; PM triage dispatches them next Sweep | ADR 0004 |
| 26 | Sweep lock and per-Ticket claims are leases in the Hub database; local lock file is only a fast pre-check | ADR 0001 |
| 27 | Manager merged into PM (Triage Run on small tier, Card Run on mid tier); obvious routing is deterministic code | ADR 0004 |
| 28 | Default schedule 30 min, floor 2 min; tiered models (small/mid/top) with per-Agent override; Reviewer defaults to a different platform than its Implementation Agent when possible | this file |
| 29 | PR routing is deterministic from PR state and the latest comment (Reviewer, Implementation, or wait for human); 3-round cap then Needs Human; every Agent comment starts with a machine-readable header; green CI required for approval to count (M1) | this file |
| 30 | From M2, Reviewer requests and human comments go to the Architect for a go/no-go before Implementation; the Architect resolves conversations it declines; the Architect and Reviewer may resolve only Agent threads (on a human thread the Architect replies and leaves it open); only humans merge in M1 and M2 planning may revisit automated merges; "no unresolved conversations" is enforced by GitHub branch protection | ADR 0002 |
| 31 | Hub and Runner always run on the same machine; Board/GitHub secrets are host-only (gh login or 0600 file read by the Runner only), never in the Hub's database; Hub shows secret status only | ADR 0003 |
| 32 | Hub has two listeners: UI on the LAN (TLS, login) and Runner API on 127.0.0.1 only; Hub-Runner secret in its own file, separate from the Runner-only token file | ADR 0003 |
| 33 | Runs restricted via each CLI's permission flags, scrubbed environment, and a per-platform sandbox-strength report in pre-flight; container sandboxing deferred | ADR 0006 |
| 34 | Runner-facing Hub API and table list agreed; the Hub, not the Runner, decides whether a Run may start | [docs/hub-api.md](docs/hub-api.md) |
| 35 | `squad init` is idempotent (re-running changes only what differs and never duplicates a job or column), installs the schedule last after every check passes, never deletes without `squad uninstall --purge`, and has a non-interactive mode; no dry-run flag | this file |
| 36 | M1 Hub pages, all read-only plus login: Needs Human (landing), Activity, Costs, Health, Config with version history; editing and the schedule switch move to M2, but Pause (operator-only, audit-logged, checked at the start of each Sweep, does not stop Runs in flight) is in M1; Ticket, PR and log text is always rendered as escaped plain text | this file |
| 37 | Prompt evaluation in M1 (`squad eval`, manual, not CI): fixed tasks per Stack on fixture repos with mechanical pass criteria, a generic-prompt baseline to test whether language-specific prompts help, and planted-defect PRs to measure Reviewer catch and false-alarm rates; every new Stack adds an eval set | this file |
| 38 | M1 is split into M1a (spike and skeleton), M1b (Go implementation loop on Claude) and M1c (PM, PO, Python, Cursor, Costs, evals) | this file |
| 39 | The Runner performs every GitHub and Board write; sandboxed Agents have no network and never hold a token | ADR 0002 (amendment), `docs/spike/m1a-findings.md` |
| 40 | Cursor runs under a Runner-owned config directory (allowlist mode, sandbox, `readBoundary: workspace`); Linux and Pi testing deferred | ADR 0006 (amendment) |
| 41 | `squad init` asks for the GitHub token (classic, `project` scope), verifies scopes and a Projects read, and stores it in a Runner-only `0600` file hidden from every Run | ADR 0002 (amendment) |
| 42 | The front half (PM, Product Owner, Architect with the Reviewer-request gate) is built before the Ready-card stand-in; the loop test of "stateless Runs plus PR comments" waits until it feeds Ready cards | this file |
| 43 | On GitHub, Ticket structure uses native primitives: sub-issues for parent/child, issue dependencies for blocked-by, and a single-select Project field `Role` (PO, Architect, Implementation); the Runner performs every write from an Agent's structured output | this file |
| 44 | One config holds several Boards, each identified by kind, owner and project; monitored repos stay squad-wide and each Board attaches a subset; one Sweep reads every Board; today's `{board, repos}` body stays valid; `squad init` updates the named Board and leaves the others | ADR 0007 |

## Deferred

- Marketing costs in the Hub
- Webhook notifications for `needs-human`
- Fully automated merges (to be discussed during M2 planning; M1 is human-merge only)
- Booting the app or testing preview environments in QA
- Container or OS sandboxing of Runs
- Running the Hub as a separate OS user (hardening)
- A richer SPA frontend for the Hub

## Milestones

### M1: Core loop (split into three steps, each runs end to end)

Common scope: GitHub Projects only; Claude and Cursor behind a Platform Adapter (Codex and Gemini in M1.5); human-only merges; Pause in the Hub; `squad eval` for Go and Python prompts.

**M1a: Spike and skeleton.** Run Claude and Cursor headless and record output format, usage reporting, permission and sandbox flags; verify GitHub Projects v2 token scopes. Build the `squad` binary with idempotent `init` (schedule installed last), the Hub with login and TLS, the loopback Runner API and leases, and a Sweep that does pre-flight and fetch only. No LLM calls. Proves plumbing, Projects access and OS scheduling.

**M1b: Implementation loop.** Implementation and Reviewer for Go on Claude: PR Trail with headers, deterministic routing, round cap, Run Ledger with heartbeats and abandonment, Needs Human, Activity and Health pages. A human writes the Ready card. Tests the riskiest idea: stateless Runs plus PR comments carry enough context.

**M1c: Front half and breadth.** PM (Triage and Card Runs), Product Owner, parent/child tickets and blocked-by, Python Agents, the Cursor adapter, Costs page, and eval sets for both Stacks.

### M2: QA, Architect and more Stacks
QA rounds 1 and 2, Architect (go/no-go gate on review requests and human comments), remaining Stacks, Hub config editing and schedule switch.

### M3: More Boards
JIRA and Trello Board Adapters with Stage mapping. Several GitHub Boards in the one config are ADR 0007, not this milestone.

## Open questions

- M1 spike (first task): run Claude and Cursor headless; capture output format, token/usage reporting, permission and sandbox flags and how strong they are.
- Database column-level schema (the API and table list are agreed; see docs/hub-api.md): finalise at the start of M1.
- Exact GitHub Projects GraphQL scopes and token types that work for Projects v2 writes: verify in the spike.
- Per-Stack prompt content (Go, Python first) and the PM, PO and Reviewer prompts: write during M1.
- Config script flow for `squad init`: the five inputs (AI platforms, repos, Agents, schedule, Board tool), pre-flight checks, Project column creation and mapping.
