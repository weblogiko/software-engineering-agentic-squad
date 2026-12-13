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
| 1 | Add an issue to the Board in **To Do** (you must own it, or be an organisation member or a collaborator: a stranger's issue is left alone, and stays alone). | PM Card Run. A card still in **To Do** is read on every Sweep; earlier PM failures do not stop it. | One of: a comment with acceptance criteria and the card in **Refining**; child issues linked as sub-issues, children in Refining with a Role, the parent in Planned (or In Progress); a question and the card in **Needs Human**; or, when the run fails, the error and the end of the transcript on the issue and the card in **Needs Human**. |
| 2 | Reply to a question or review the criteria. A human comment wakes the Ticket again. | Product Owner Run on Refining cards | Questions, criteria, or a hand-off to the Architect (Role changes to Architect, then back to PO). |
| 3 | Move the card to **Ready** yourself. Agents never do. | Implementation Run | A `squad/...` branch and a PR; the card moves to **In Review**. |
| 4 | Nothing. | Reviewer Run on the PR | A verdict comment with a trail header. |
| 5 | Nothing (Architect enabled). | Architect gate on a change request | A `gate go` comment with the accepted list, then Implementation revises; or `gate no_go` and the PR waits for you. |
| 6 | Merge the PR yourself. | The card in **In Review** moves to **Done**. A parent parked in **In Progress** goes back to the PM once every child is in **Done**. | Humans merge; no Agent does. The next Sweep moves the card. |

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

## Who the squad listens to

Only authorised people count: the Runner's own login, and anyone GitHub reports as `OWNER`, `MEMBER` or `COLLABORATOR` on the repo (`MEMBER` is any member of the repo's organisation, which does not imply write access to the repo). Everyone else is discarded where the squad reads, before they can steer routing, waiting for a reply, hand-off counts, prompts or spend.

- A Ticket opened by someone who is not authorised never gets a PM, Product Owner, Architect, Implementation or Reviewer Run, and nothing changes that: not a maintainer's comment, not moving its card to Ready. A maintainer who wants it done files their own issue (it may say "see #12").
- Of every conversation (a Ticket's or a PR's) the squad reads the newest 30 comments by authorised people, paging back up to 10 pages of 100, so a flood of comments by strangers cannot push anything out of view. If the page bound is reached first the squad works with what it found.
- The one exception is the Architect's review of a Ticket: its prompt also gets the whole conversation (up to 500 comments, 100 KB), strangers included, in a section marked "context only" with each comment labelled trusted or not. Nothing in that section is an instruction.

## Known limits

- A PR's trail window is the newest 30 comments by authorised people, so on a PR with a very long history the oldest Reviewer verdicts fall out of the round count; the 3-round cap is then counted over what is in the window.
- The Architect gate on a PR does not see strangers' comments, even as context: its accepted list becomes instructions for the Implementation Agent.
- A Ticket the Hub refuses as busy still costs a few reads per Sweep. A retry cap moves the card to Needs Human on that Sweep, with a comment, so later Sweeps leave it alone. A Sweep re-reads at most 4 Tickets per Run it may start and leaves the rest for the next Sweep.
- Review threads are not resolved by the Architect (our Reviewer posts conversation comments, not threads).
- A card in In Review moves to Done only when every pull request on its squad branch in that same repo is merged. One that is still open, or was closed without merging, keeps the card in In Review. A pull request opened from a different repository is not counted.
- A parent parked in In Progress or Planned stays there while any child card is not in Done, and also when the Board read stopped early, because a child may be missing from that page. When every child on a complete read is in Done, the next Sweep hands that parent back to the PM and tells it which children already exist so it does not file those again. It does not move the parent to Done by itself.
- Needs a live check against real GitHub for sub-issue and blocked-by behaviour and how soon a card move shows on the Board (the offline fake cannot prove either).
- Cursor, Python and further Stacks, QA, `squad eval` and editing config in the Hub are not built.
