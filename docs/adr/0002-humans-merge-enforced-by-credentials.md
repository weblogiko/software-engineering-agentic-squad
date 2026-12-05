# Agents never merge or touch the default branch; enforced by credentials, not prompts

Agents may create branches, push to feature branches, open PRs, comment, and move Tickets between Stages; only a human merges. This is enforced by a Runner-held token scoped to feature branches and PRs plus branch protection on the default branch, because Ticket and PR text is untrusted input (prompt injection) and a prompt instruction is not a control. Auto-merge after Reviewer approval and the second QA pass may later become an opt-in per-repo setting.

## Consequences

- A newly added repo is `pending` until the Runner's pre-flight confirms the token can access it and the default branch is protected; only then is it `active` and cloned. Where protection can't be verified (e.g. plans without branch protection), the repo stays blocked unless a user explicitly acknowledges the risk on the host (not from the Hub), since that weakens a safety control.
- Branch protection must also require conversation resolution before merging. Agents may resolve only threads opened by Agents; on a thread opened by a human, an Agent (including the Architect) replies and leaves it open, so the merge gate cannot be satisfied by Agents alone. Fully automated merges are out of scope for M1 and will be revisited in M2 planning.
