# Agents never merge or touch the default branch; enforced by credentials, not prompts

Agents may create branches, push to feature branches, open PRs, comment, and move Tickets between Stages; only a human merges. This is enforced by a Runner-held token scoped to feature branches and PRs plus branch protection on the default branch, because Ticket and PR text is untrusted input (prompt injection) and a prompt instruction is not a control. Auto-merge after Reviewer approval and the second QA pass may later become an opt-in per-repo setting.

## Consequences

- A newly added repo is `pending` until the Runner's pre-flight confirms the token can access it and the default branch is protected; only then is it `active` and cloned. Where protection can't be verified (e.g. plans without branch protection), the repo stays blocked unless a user explicitly acknowledges the risk on the host (not from the Hub), since that weakens a safety control.
- Branch protection must also require conversation resolution before merging. Agents may resolve only threads opened by Agents; on a thread opened by a human, an Agent (including the Architect) replies and leaves it open, so the merge gate cannot be satisfied by Agents alone. Fully automated merges are out of scope for M1 and will be revisited in M2 planning.

## Amendment (M1a spike, 2026-12-06)

The spike (`docs/spike/m1a-findings.md`) found that both CLIs lose network access inside their sandboxes, so a sandboxed Agent cannot push, comment or move a Ticket. **The Runner, not the Agent, performs every GitHub and Board write**, from the Agent's structured output or from files it leaves in the worktree. The GitHub token therefore never reaches an Agent: it lives in a Runner-only `0600` file, is never placed in a Run's environment, arguments or prompt, and its path is on every Run's deny-read list. `squad init` asks for the token, checks its scopes and a Projects read before saving it. A classic token with the `project` scope is required in M1; fine-grained tokens are unverified and unsupported for now.
