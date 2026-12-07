# Trying the front half end to end

This is a checklist for a first real run of the PM, Product Owner, Architect, Implementation and Reviewer loop. Nothing here is automated; each step says what you should see.

## Set up

1. `squad init`, and on the agents step choose the **Full squad** preset (or pass `--agents pm,product-owner,architect,implementation-go,reviewer`). The Hub config's `enabled_agents` decides which Agents may run; an Agent that is not listed is refused by the Hub.
2. Use a **scratch repo and a scratch Project** first. The Runner creates issues, sub-issues, comments and PRs under your token's account.
3. The Project needs the mandatory columns (`squad init` offers to create them). The Runner creates the `Role` field (PO, Architect, Implementation) the first time the PM splits a Ticket. Check the token has the `project` scope.
4. Set the Runner's budget: `budget_daily_usd` in the Hub config (0 means no limit).

## Walk the loop

| Step | You do | Next Sweep does | You should see |
| --- | --- | --- | --- |
| 1 | Add an issue to the Board in **To Do** (you must own it, or be a member or collaborator: a stranger's issue is left alone). | PM Card Run | One of: a comment with acceptance criteria and the card in **Refining**; child issues linked as sub-issues, children in Refining with a Role, the parent in Planned (or In Progress); or a question and the card in **Needs Human**. |
| 2 | Reply to a question or review the criteria. A human comment wakes the Ticket again. | Product Owner Run on Refining cards | Questions, criteria, or a hand-off to the Architect (Role changes to Architect, then back to PO). |
| 3 | Move the card to **Ready** yourself. Agents never do. | Implementation Run | A `squad/...` branch and a PR; the card moves to **In Review**. |
| 4 | Nothing. | Reviewer Run on the PR | A verdict comment with a trail header. |
| 5 | Nothing (Architect enabled). | Architect gate on a change request | A `gate go` comment with the accepted list, then Implementation revises; or `gate no_go` and the PR waits for you. |
| 6 | Merge the PR yourself. | - | Humans merge; no Agent does. |

## Where to look

- Hub `/` (Needs Human), `/activity`, `/costs`, `/status`, `/config`, and **Pause** for operators. Pause stops new Sweeps and new Runs; Runs already started finish.
- `squad sweep` prints each decision. Lines such as `[not dispatched] owner/repo#12: ...` give the reason a card was skipped (blocked by an open Ticket, author not trusted, waiting for a reply, wrong Stage or Role).
- Transcripts are under the squad home's logs directory.

## Things worth checking and telling us about

- Does the PM split Tickets the way you would? Are the child Roles right?
- Does the PO ask too many or too few questions? Is the 2-round cap on Architect hand-offs about right?
- Does the Architect gate stall PRs too often (it applies to Reviewer change requests and to human comments, not to CI failures or to answers to an Agent's question)?
- Does the first Implementation Run get enough context from the Ticket body, the criteria comments and the thread?
- Are the Hub pages showing what you need first?

## Known limits

- A card a human moves to Ready does not count as adopting a stranger's issue; only a trusted comment does.
- Review threads are not resolved by the Architect (our Reviewer posts conversation comments, not threads).
- A PM split's "waiting" parent is not moved on automatically when the children finish.
- Needs a live check against real GitHub for sub-issue and blocked-by behaviour and how soon a card move shows on the Board (the offline fake cannot prove either).
- Cursor, Python and further Stacks, QA, `squad eval` and editing config in the Hub are not built.
