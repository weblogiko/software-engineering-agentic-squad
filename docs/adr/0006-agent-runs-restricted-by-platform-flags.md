# Agent Runs are restricted through each CLI's own permission flags and a scrubbed environment

Branch protection and scoped tokens (ADR 0002) do not stop a prompt-injected Ticket from making an Agent read host files such as the Runner's secrets or SSH keys. Each Platform Adapter therefore launches Runs with the platform's tool and file restrictions (worktree-only file access, denied network and shell commands where supported), and the Runner starts every Run with a scrubbed environment containing only what it needs; secret files and the Hub's data live outside any worktree with `0600` permissions. Pre-flight reports each platform's sandbox strength (strong, partial, none) so the user knows what is enforced. We deferred container or OS sandboxing because it is heavy on a Raspberry Pi and conflicts with repos that need Docker themselves.

## Amendment (M1a spike, 2026-12-06)

- **Claude** is restricted by flags: `--restricted`, `--permission-mode dontAsk`, and `--settings` enabling the sandbox with a deny-read list. Strong on macOS.
- **Cursor** is restricted by a Runner-owned config directory (`CURSOR_CONFIG_DIR`), not flags alone: `approvalMode: allowlist`, `sandbox: {mode: enabled, readBoundary: workspace}`, and an allowlist containing no interpreter or general-purpose command. The Adapter refuses to run if the effective mode differs. Strong on macOS; an enforcement hook is an optional extra layer, never a boundary.
- The scrubbed environment must keep `USER` on macOS (Claude's keychain login) and must drop `ANTHROPIC_API_KEY`, `CURSOR_API_KEY` and `GROK_BUILD_API_KEY` unless the user chose API-key mode.
- The executable path of each CLI is host config; a bare `cursor-agent` on `PATH` may be Grok.
- Linux and Raspberry Pi behaviour is unverified and deferred to a later version.

## Amendment (CLI versions, 2026-12-10)

- Claude Code 2.1.337 is launched with `--restricted`. That is the strong macOS setup from the M1a spike.
- Claude Code 2.1.233 rejects `--restricted`. The run still passes the sandbox deny-read settings and does not pass `--add-dir`. File tools stay in the working directory. Pre-flight reports that build as partial on macOS.
- Grok 2.0.15 is the launcher implementation. Cursor-managed inference rejects `--json-schema`; the run retries once without that flag. Another Grok version fails pre-flight.
