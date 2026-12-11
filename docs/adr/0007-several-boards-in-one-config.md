# Several Boards share one config and one Sweep

The work this records was framed as multiple dashboards. Dashboard is not a term here: `CONTEXT.md` already refuses it as a name for the Hub, and the container that holds Tickets is a Board. One Hub config body will hold more than one Board. One Sweep reads every Board in that body. A body written for today's single Board stays valid, and the single-Board `squad init` path stays the baseline. This ADR records the shape only; it does not change `squad init`, validation, or the Sweep. A follow-up implements it.

It does not supersede ADR 0001 (one Sweep lease), ADR 0002 (one Runner-only GitHub token, and a monitored repo stays pending until pre-flight), ADR 0003 (one fixed user-level schedule unit), roadmap decisions 35 and 36, or the hub-api rules for the budget guard, Pause of the whole Hub, and append-only `config_versions` with a single active body. ROADMAP milestone M3 (JIRA and Trello adapters) is a different decision: those tools add a `kind` to the list below and define their own identity in their own ADR.

## Identity

A Board in the config is identified before any init or Sweep rule, by the triple a `BoardRef` already uses: `kind`, `owner`, and `project` number. There is no second id, slug, or display name. The GitHub project title is not part of the identity. Owner match is case-insensitive; the project number is an integer. Every Board this design adds has `kind` `github-projects`. Two entries with the same triple are invalid. An unknown kind is invalid, with the same support rule as today's `board.kind`.

## Config shape

These fields stay on the one body, once each: `concurrency`, `retry_limit`, `budget_daily_usd`, `enabled_agents`, and `repos`. `repos` is still the monitored-repo list (`full_name`, `stack`). Pending and active stay a fact about that repo from pre-flight (ADR 0002), stored once in the Hub's `repos` table. Stack is a fact about that repo. Boards do not get their own copies.

The body has three valid shapes.

**No Board yet (the seeded default).** `board` is absent and `boards` is absent or empty. This is `DefaultConfig`, and any active body stored before `squad init` has set a Board. `Validate` accepts it. The Runner does not report that version invalid and does not substitute a cached body. Pre-flight still fails `board: configured` with "no Board is configured; run: squad init", and the Sweep does not fetch. That is the path a fresh Hub already takes.

**One Board (today's body).** `board` is the BoardRef. `boards` is absent or empty. `board` has no `repos` field. Every name in `repos` is attached to that Board. A legacy body that already validates keeps validating, and a Sweep that was going to run is not stopped by the new rules.

**More than one Board.** `boards` is a non-empty array and `board` is absent. Each entry is a BoardRef plus `repos`: the full names of the monitored repos whose Tickets on that Board the Sweep may work. That name list may be empty. The same full name may appear on more than one Board and must not appear twice on one Board. Every attached name matches a squad-wide `repos` entry, case-insensitively. Every squad-wide `repos` entry is attached to at least one Board. Names and stacks are not repeated onto the Board; the Board stores names only.

Setting `board` and a non-empty `boards` together is invalid. The Runner keeps the previous config and reports the invalid version, which is the rule in `docs/hub-api.md`. `squad init` never writes that combination.

`squad init` keeps shape 1 for a single Board it stored itself, and writes shape 2 when it adds a second. A later edit may store a one-element `boards` array; that shape is valid, and its attachment is the explicit list (a subset is allowed). Only shape 1 means "every monitored repo". Checks that already apply to a legacy body keep their current error text. New errors are for `boards`, for `board` together with a non-empty `boards`, and for a `repos` list sitting inside a legacy `board`. That last check reads the raw JSON. A typed decode drops unknown fields, so the decoded `BoardRef` has no `repos` list, and a check written only against the struct accepts the body as shape 1.

```json
{
  "concurrency": 1,
  "retry_limit": 3,
  "budget_daily_usd": 0,
  "enabled_agents": ["implementation-go"],
  "repos": [
    {"full_name": "acme/api", "stack": "go"},
    {"full_name": "acme/web", "stack": "javascript"}
  ],
  "boards": [
    {
      "kind": "github-projects",
      "owner": "acme",
      "project": 1,
      "columns": {"To Do": "To Do"},
      "repos": ["acme/api"]
    },
    {
      "kind": "github-projects",
      "owner": "acme",
      "project": 2,
      "columns": {"To Do": "To Do"},
      "repos": ["acme/api", "acme/web"]
    }
  ]
}
```

The column maps above are shortened. A stored Board still maps every mandatory Stage, as today's `BoardRef` does.

`GET /config` still returns this one active body. The Runner does not ask for a Board by id.

## Repositories and the Sweep

A monitored repo stays squad-wide: one stack, one pending-or-active status, one pre-flight, one host acknowledgement, one place in PR work. The same repo may be attached to more than one Board.

Attachment is the `repos` name list on a Board in shape 2, and the whole squad-wide list in shape 1. A Ticket's repo comes from the Board Adapter. On GitHub that is the issue's repository (`owner/name`).

One Sweep reads every configured Board, in stored order. There is no selected Board, no per-Board schedule, and no second OS unit. ADR 0001's lease and ADR 0003's single user-level unit stay as they are. The Runner loads the active body, then takes the lease. The lease records the version that is active at that moment. When the loaded version and the leased version differ, the Sweep loads the active body again and uses that later body for pre-flight, fetch, and dispatch, so the Boards it works are the ones in the published config. A publish that arrives after that second load is the next Sweep's. The lease row keeps the version `StartSweep` stored. This ADR does not add a body to the lease response. Pre-flight still runs the platform checks and the one token check once. It then checks every Board. A Board that cannot be read, or that lacks a mandatory column, fails the whole Sweep before fetch or dispatch, including Boards that passed. A repo check still blocks only that repo. On a shape 1 body the check names stay `board: project` and `board: columns`. On a shape 2 body they include the identity, including when that body has one entry: `board acme/1: project`, `board acme/1: columns`.

After fetch, each open issue is handled from how many configured Boards contain that Ticket. Ticket identity stays `owner/name#number`, compared case-insensitively, not the Project item id.

- The Ticket is an item on two or more configured Boards. The Sweep does not dispatch it and does not move any of those cards. It records a warning with the Ticket ref and each `owner/number`, and no Ticket text. If any copy sits in that Board's Needs Human column, the existing streak report still runs, once for the ref.
- The Ticket is on exactly one Board, and its repo is missing from `repos` or is not active. Dispatch is unchanged from today: the card is not a candidate. A card already in Needs Human is still reported, including when the repo is not active.
- The Ticket is on exactly one Board, and its repo is monitored and active, but that Board does not attach it. This happens only in shape 2, when some other Board attaches the repo. The Sweep does not dispatch it, does not move it, and does not put it in Needs Human. If the card is already in Needs Human, the streak report still runs.
- The Ticket is on exactly one Board, and its repo is monitored, active, and attached. It is a candidate on that Board, as today's single Board treats an active repo.

The item read stays bounded at today's limit of 1000 items per Board. The Sweep does not page past that limit. Counting Boards is trustworthy only from a complete read. When more than one Board is configured and any of those reads is truncated, a Ticket visible on one Board may also sit on a page that was not returned, so the Sweep does not dispatch or move any Ticket in that Sweep. It still records the truncation on the fetch summary, and the Needs Human streak report still runs for copies the read returned. A single configured Board keeps today's behavior: the Sweep works the items the read returned, and the summary says the read was truncated.

Pull-request work is unchanged and is not repeated per Board: every active monitored repo, whether or not a given Board attaches it. Draft items with no repo are still ignored. The PM's allowed repo list for a parent is the active repos attached to the Board that parent was dispatched from. A child Ticket is filed in one of those repos and added to that same Board, not to the other Boards that happen to attach the repo. The Role field (decision 43) is ensured on the Project being worked, per Board.

Pause, the daily budget, concurrency, and the retry limit are applied to the Sweep as a whole. A Run on any Board draws on the same counters. Enabled Agents stay the one list on the body.

On a shape 2 body the fetch record names each Board by owner and project. On a shape 1 body the summary stays the shape it has today.

## `squad init`

Decision 35 stays the baseline. Init is idempotent, changes only what differs, adds missing columns, never deletes a column, never deletes a Board, never deletes a host risk acknowledgement, and never installs a second schedule unit. The one unit is still installed last, after the checks pass. Flags that are omitted keep the stored value. A run that fails a check writes nothing. The publish carries the version this run read. In the same transaction as the append, a version that is no longer the active one writes nothing, and the run reports that the config changed. The operator runs init again. Init does not fold its edit into the newer body, so two `--update-board` runs that read the same body cannot erase each other's Board.

While the stored config has no `boards` array, the flags behave as they do today. `--board owner/number` sets the single Board, and a different owner or project replaces it. `--repos` replaces the whole squad-wide list, including when `--board` is omitted and the current Board is kept. An empty `--repos` on this path stays omitted, as today, so it does not clear that list. The wizard's seven steps are that path. Accepting the suggested Project and the suggested repos changes nothing if nothing differs.

`--update-board owner/number` names the one Board this invocation adds or updates. It may be passed once. Together with `--board`, or passed twice, it is a usage error and changes nothing. On an empty config it writes shape 1. When the name matches the only stored Board and that body is shape 1, the result stays shape 1 and `--repos` still replaces the whole list.

When the name is a different Project and the body is shape 1, `--update-board` keeps that Board and adds the named one. The stored Board becomes `boards[0]` with its current column map copied and its attachment set to the current squad-wide names. The new Board is appended. Its columns are the ones init ensures on that Project. Its attachment is `--repos`. Omitting `--repos` leaves the new Board with no repos, and init prints the same warning as a Squad with no repos. The kept Board's Project is not called. Squad-wide `repos` becomes the union of the attachments. Stored spelling and stack are kept for names that were already monitored. A name new in `--repos` is appended in flag order. Names dropped from the named Board, and not attached to any remaining Board, leave the squad-wide list. A stack in `--repos` that disagrees with the stored stack fails the run and changes nothing.

When the stored body is shape 2, `--board` is an error and changes nothing (`the config stores boards; pass --update-board owner/number`). `--repos` without `--update-board` is an error and changes nothing (`--repos replaces one Board's repos; pass --update-board owner/number`). `--update-board` finds the entry by owner and project, or appends one, and the body stays shape 2, including when only one entry remains. It ensures columns only on the named Project. Other Projects are not called. `--repos` replaces that entry's attachment and no other Board's. Omitting `--repos` leaves an existing entry's attachment as stored, and leaves a Board that is being added with no repos. Passing `--repos` with no names (`--repos=`) is a present empty list and clears the named Board's attachment. Squad-wide `repos` is then the union, under the same stack rule. A case-only difference in owner or full name is the same Board or repo and does not rewrite the stored spelling. A new config version is written only when the body differs, authored by `host`, as today. Other entries are copied through unchanged, including column maps and attachments the operator did not name.

`--agents`, `--platforms`, `--interval`, and the token flags stay squad-wide. `--agents` still replaces the whole enabled-Agent list when it is present. None of them is stored on a Board.

In the wizard, once a Board is stored, step 3 shows every stored `owner/number` and asks for the Project this run adds or updates. The suggestion is the first stored Board. Naming the Board on a shape 1 body, or accepting it, stays on the baseline path. Naming a different Project on a shape 1 body asks "Keep OWNER/N and add this Project as another Board?"; the default is no, which is today's replacement. Yes follows the `--update-board` add. On a shape 2 body every answer is an `--update-board` of the named Project: there is no replace-all question, and accepting the suggestion updates that one entry and leaves the others. The repo step then applies only to the Board this run named. A Board just added starts with no suggested repos; any other Board's repos are shown as unchanged, not copied onto the new one. The review step lists every Board that will remain and marks the ones this run did not name as unchanged. Init still changes nothing until that confirmation.

## What stays squad-wide

One daily budget and the hub-api budget guard, one concurrency limit, one retry limit, Pause for the whole Hub, one Runner-only GitHub token, one AI platform in the host config, one schedule unit, and one active config body in an append-only version list. Per-Board copies of those are a new ADR that names the decision it replaces. This one does not.

## Considered options

A current Board, chosen at runtime or given its own schedule unit, would be a second source of "which Board" beside the config, and it needs a second lease or a second OS unit. ADR 0001 and ADR 0003 already forbid both. One Sweep reading every Board needs neither.

Giving each Board its own repo records (stack, pending, active) would let two Boards disagree about one repository. The monitored repo stays one squad-wide record; a Board only names which of those repos its Tickets may use.

Leaving repos as a flat list with no attachment would make "which repos this Board includes" impossible to say, so a Ticket on one Board could be worked in a repo that was only meant for another. Attachment is that rule. The unattached-but-monitored case is a Ticket whose repo is on the squad-wide list because some other Board attaches it.

Treating every `--board` as "replace the whole set" would drop Boards, columns, and jobs the operator did not name. That remains the baseline only for a shape 1 body. On a shape 2 body, init names one Board by owner and project and leaves the rest.

Writing a shape-2 body so that today's `Validate` rejects it, and an older Runner keeps its previous config, would require a `board` that is not a Board. Today's checker ignores unknown JSON fields and accepts a missing `board`, so a `boards` array alone is a valid body with no Board: the Runner caches it and pre-flight stops with "no Board is configured" instead of falling back. A sentinel `board` on every multi-board body would contradict the rule that `board` together with `boards` is invalid. Shape 2 is written and read by the same `squad` binary (ADR 0005). The upgrade replaces the older binary; that binary is not a second reader this shape has to satisfy.

## Consequences

- Until the follow-up lands, the code is the single-Board path this ADR calls the baseline. The follow-up changes `ConfigBody` and `Validate`, `squad init`, and the Sweep's pre-flight, fetch, and dispatch. It does not add a schedule unit, a Board selector, or a second token, budget, or Pause.
- The seeded body, with neither `board` nor `boards`, stays valid. The follow-up's `Validate` accepts it, and pre-flight remains the check that stops a Sweep with no Board.
- An item read still stops at 1000 items. With more than one configured Board, a truncated read means that Sweep does not dispatch or move Tickets.
- Operators who re-run today's `squad init --board owner/number` against a body that stores `boards` get an error and no write, so a habit from the single-Board path cannot collapse the list.
- One broken Board stops the Sweep for the others. The operator fixes that Board or publishes a new config version that omits it. Init itself has no delete: dropping a Board is an edit of the whole body (Hub config editing, when that exists), which appends a version and leaves the previous one in the history.
- A Ticket that humans have put on two configured Boards sits untouched until it remains on one. Pull requests in its repo are still reviewed if the repo is active.
