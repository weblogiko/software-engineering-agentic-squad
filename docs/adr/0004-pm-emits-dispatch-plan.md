# The PM emits a validated Dispatch Plan; the Runner launches every Run

Obvious routing (Stage, Stack, last-comment author) is computed by deterministic code; for what the rules cannot classify, the PM runs a Triage Run over the fetched input and returns a structured Dispatch Plan (Agent, Ticket, repo, dependencies, reason) instead of spawning subagents inside its own session. Runner code validates the plan (Agent enabled, Ticket not needs-human, repo monitored, budget available) and launches each Run as a separate CLI process with its own Ledger entry, heartbeat, worktree, usage capture and concurrency limit. We rejected native CLI subagents because they hide per-Agent usage, can't be limited or killed individually, differ across AI platforms, and make the triage session as long-lived as its slowest child.

## Consequences

- Agents never spawn other Agents. When an Agent (e.g. the PM) needs another Agent's work it creates a child Ticket carrying a Role field (PO now, Architect later) and linked to its parent; the PM's triage sees it on the next Sweep and plans the Run. Handoffs therefore cost one Sweep each, and all work stays visible and editable on the Board.
