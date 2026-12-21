# Hub API (Runner-facing)

Served on the Hub's `127.0.0.1`-only listener, authenticated with the Runner-to-Hub secret (ADR 0003). The Runner is always the caller; the Hub never calls the Runner. Design status: agreed, not yet implemented.

## Calls

| Call | When | Hub behaviour |
|------|------|---------------|
| `GET /config` | Start of each Sweep | Returns current config with a version number. The Runner validates it and, if invalid, keeps the previous config and reports an error event. |
| `POST /sweeps` | After pre-flight | Records the Sweep and grants the Sweep lease, or refuses with `409 sweep-active`. Optional body `{"started_by":"manual"}` or `"scheduled"`; an empty body stores `unknown`. |
| `POST /sweeps/{id}/preflight` | During pre-flight | Records each check (platform login, token scopes, sandbox strength, repo status) for the config page. |
| `POST /runs` | Per planned Run | Checks the budget guard, retry cap and that no other Run holds the Ticket, then grants a Run lease or refuses with a reason. |
| `POST /runs/{id}/heartbeat` | About every 30 to 60 s | Renews the lease. A missed heartbeat past the timeout marks the Run abandoned. |
| `POST /runs/{id}/finish` | At exit | Stores status, exit code, tokens, estimated cost and log path. |
| `POST /events` | Any time | Free-form activity (card moved, PR commented, needs-human set) for the activity feed. |
| `GET /runs?ticket=...` | During triage | Active and past Runs for a Ticket. |

## Tables

`users`, `config_versions`, `sweeps`, `runs`, `run_usage`, `events`, `repos`, `price_table`.

## Rules

- **The Hub decides whether a Run may start**, in one transaction, so the budget guard, retry cap and one-Run-per-Ticket rule cannot be bypassed or raced. The Runner never decides this alone.
- **Leases are columns, not a table:** `lease_expires_at` on `sweeps` and `runs`, renewed by heartbeats.
- **Config is append-only.** Every edit creates a `config_versions` row with its author; rollback re-activates an older version. This is the audit log required by ADR 0003.
- **Usage is stored per Run** (`tokens_in`, `tokens_out`, `tokens_cached`, `usd_estimated`, a `measured` flag for the unmeasured bucket, and the price version used). The price table is applied at query time so changing prices re-prices history.
- **No automatic retry in the API.** The Runner decides whether to retry; the Hub counts attempts per Ticket and refuses past the cap.

## Implementation notes (M1a)

Details fixed while building the first version. The wire types live in `internal/api`.

- **Added calls.** `POST /sweeps/{id}/heartbeat` and `POST /sweeps/{id}/finish` (a Sweep lease must be renewable and releasable, as ADR 0001 says), and `GET /health` for pre-flight. A Run heartbeat also renews its Sweep's lease.
- **Timing.** Heartbeat about every 45 s; a Run lease lasts 150 s (three missed heartbeats); a Sweep lease lasts 300 s. Lapsed leases are marked `abandoned` inside every deciding call and by a 15 s timer.
- **Refusals.** `POST /runs` answers `409` with `{"error":"refused","reason":...}`. Reasons: `agent-disabled` (nothing is enabled in the default config), `repo-not-active`, `ticket-busy`, `retry-cap`, `budget-exhausted`, `concurrency-limit`, `sweep-not-active`. `POST /sweeps` answers `409 sweep-active` or `409 paused`.
- **Retry cap.** Failed and abandoned Runs of a Ticket since its last succeeded Run are counted; cancelled Runs are not. A success resets the count. A Sweep that reports the card in Needs Human (`ticket.needs-human`) closes the streak too, and the next Run starts at attempt 1. The report matches the Ticket even when the repo name's letter case differs from the Runs. Counting the column in the fetch summary does not close the streak, and neither does moving the card without a Sweep, because the Hub never reads the Board. The Sweep prints `[needs-human]` when the Hub accepted the report and a warning when it did not. The mark is `retry_clears.after_rowid`, the last Run row that no longer counts, so a Run that starts in the same second still counts. Any accepted report closes every failure already stored for that Ticket. Which Sweep sent it, and whether that Sweep is still running, does not matter. A failure recorded after the report still counts, including a Run that was already going and fails when it finishes. The Sweep posts the report for every issue card in the column, including a closed issue and a repo that is not active. The mark outlives the event, which is pruned. Events already stored when the table is created are backfilled. The event and the mark commit together. On a `retry-cap` refusal the Runner comments on the Ticket with that reason and moves the card to Needs Human, then reports `ticket.needs-human`, which closes the streak. A comment that does not post puts the card back, unless a person moved it while the comment was posting, in which case that newer column stands. A report the Hub rejects leaves the streak open and the Sweep says so. The next Sweep tries the hand-off again. The PM is exempt: a To Do card is read on every Sweep, and a failed PM run is written onto the Ticket (a comment, and the card moves to Needs Human) instead of being refused.
- **Budget guard.** Estimated spend of Runs started since 00:00 UTC against `budget_daily_usd` (0 means no limit).
- **Pause.** Refuses new Sweeps only; Runs in flight keep their lease and may finish.
- **Pre-flight storage.** Checks are stored as `events` with kind `preflight` (no extra table). A check naming a repo sets its status: `ok` makes it `active`, `fail` blocks it, `warn` leaves it `pending`.
- **Finish.** Idempotent for the same status. A Run the Hub already marked abandoned keeps that status, but its usage is still recorded and the call answers `409 run-abandoned`.
- **Config.** The first call seeds an inert version 1 (no Agent enabled). Editing is M2; the Hub stores versions append-only and one is active.
- **Sweep start source.** `POST /sweeps` stores `started_by` on the Sweep row: `manual`, `scheduled`, or `unknown`. The scheduled OS job sets `SQUAD_SWEEP_TRIGGER=scheduled`; a person running `squad sweep` is `manual`. Rows stored before that column existed stay `unknown`.
