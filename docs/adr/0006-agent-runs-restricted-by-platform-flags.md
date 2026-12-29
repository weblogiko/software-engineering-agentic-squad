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

## Amendment (Grok 2.0.21, 2026-12-13)

- Grok 2.0.21 uses the same command line as 2.0.15. Checked on this machine (`grok 2.0.21 (87734434fd21, public 1.0.112)`): `--json-schema`, `--no-auto-update`, `--sandbox`, the permission and tool flags, and `status --format json` (`isAuthenticated`) are still accepted. The schema retry is unchanged. Another Grok version fails pre-flight.

## Amendment (Grok sandbox removed, 2026-12-13)

- Grok runs do not pass `--sandbox`. This machine's kernel has no Landlock, and Grok 2.0.21 refuses every profile except `devbox`, which does not enforce a deny list.
- `--permission-mode auto` checks a tool call before it runs. Shell prefixes are not passed as `--allow`, so a command is not pre-approved. A headless run refuses a call the check will not allow. Deny rules still block Read, Edit, Write and Grep of the squad home and `~/.ssh`. Pre-flight reports Grok sandbox strength as none.

## Amendment (Grok schema retry, 2026-12-13)

- Cursor-managed inference still rejects `--json-schema`. Grok 2.0.21 prints `grok: still waiting for Grok's background service to start` on stderr before that refusal, and it echoes a system init and the user prompt on stdout before it exits. The retry reads the full stderr and treats that echo as not the model acting. A model or tool line means the attempt is not retried.

## Amendment (Grok 2.0.30, 2026-12-29)

- Grok 2.0.30 uses the same command line as 2.0.15 and 2.0.21. Checked on this machine (`grok 2.0.30 (29e2cd0dffd3, public 1.0.121)`): `--json-schema`, `--permission-mode auto`, the tool flags, and `status --format json` (`isAuthenticated`) are still accepted. `--no-auto-update` is still accepted even though `--help` no longer lists it. Cursor-managed inference still rejects `--json-schema` after the same startup progress line and the echoed system init and user prompt. Another Grok version fails pre-flight.
