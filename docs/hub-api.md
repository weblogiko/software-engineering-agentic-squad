# Hub API (Runner-facing)

Served on the Hub's `127.0.0.1`-only listener, authenticated with the Runner-to-Hub secret (ADR 0003). The Runner is always the caller; the Hub never calls the Runner. Design status: agreed, not yet implemented.

## Calls

| Call | When | Hub behaviour |
|------|------|---------------|
| `GET /config` | Start of each Sweep | Returns current config with a version number. The Runner validates it and, if invalid, keeps the previous config and reports an error event. |
| `POST /sweeps` | After pre-flight | Records the Sweep and grants the Sweep lease, or refuses with `409 sweep-active`. |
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
