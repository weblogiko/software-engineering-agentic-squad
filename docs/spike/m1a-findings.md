# M1a spike findings

Run on 2026-12-05/06, macOS (arm64), by actually executing the CLIs. Versions: Claude Code 2.1.337, Cursor CLI 2026.12.04-3564be9, `gh` 2.98.0. Emails, org IDs and tokens are stripped. All experiments ran in a throwaway git directory outside this repo. The GitHub test Project was created and deleted (see section 3).

Linux was not tested; the sandbox results for Claude (macOS Seatbelt) will differ in mechanism on Linux (bubblewrap) and must be re-checked on the Raspberry Pi target.

## Summary

| Question | Claude | Cursor |
|----------|--------|--------|
| Headless launch | `claude -p "<prompt>"` | `cursor-agent -p "<prompt>"` |
| Machine-readable output | `--output-format json` or `stream-json` (needs `--verbose`) | `--output-format json` or `stream-json` |
| Tokens | yes, per model, with cache split | yes, one total (input, output, cache read, cache write, reasoning) |
| Cost in USD | yes (`total_cost_usd`, a list-price figure even on a subscription) | **no** |
| Structured output | `--json-schema` works | no equivalent found |
| Spend cap per Run | `--max-budget-usd` works (stops the Run) | none found |
| Non-interactive login check | `claude auth status` (exit 1 if logged out; free) | `cursor-agent status --format json` (**exit 0 even when logged out**; read `isAuthenticated`) |
| File restriction | strong with `--restricted` plus sandbox settings | strong only in a specific config (allowlist mode, `sandbox.mode: enabled`, `readBoundary: workspace`, no allowlisted interpreters); **none by default** and none under the user's existing `unrestricted` mode |
| Network restriction | sandbox setting blocks it | sandbox blocks it (same config) |

Three things need a decision from you; they are listed at the end under "Decisions needed". Note that the Cursor restriction results were corrected after a second round of tests (section 2): the first round ran under the user's own permissive Cursor config.

## 1. Claude CLI

### Launch and output

```
claude -p "Reply with exactly: pong" --output-format json --model haiku \
  --no-session-persistence --tools "" < /dev/null
```

Always redirect stdin (`< /dev/null`), otherwise it waits 3 s and prints a warning. Exit code 0 on success, 1 on error. Sample result (trimmed, session id removed):

```json
{
  "type": "result", "subtype": "success", "is_error": false, "terminal_reason": "completed",
  "result": "pong", "num_turns": 1, "duration_ms": 1534, "duration_api_ms": 747,
  "total_cost_usd": 0.00072869,
  "usage": { "input_tokens": 2, "cache_creation_input_tokens": 3600,
             "cache_read_input_tokens": 649, "output_tokens": 4 },
  "modelUsage": { "claude-haiku-5-5": { "inputTokens": 2, "outputTokens": 4,
      "cacheReadInputTokens": 649, "cacheCreationInputTokens": 3600,
      "costUSD": 0.00072869, "costBasis": "list" } },
  "permission_denials": []
}
```

- `stream-json` (needs `--verbose`) emits one JSON object per line: `system/init`, `assistant` (text or `tool_use`, each with `usage`), `user` (tool results), `rate_limit_event`, then a final `result` object identical to the `json` output. The Runner can use the stream for heartbeats and take usage from the final `result`.
- Structured output: `--json-schema '<schema>'` returns the validated object in `structured_output`. Tested with a Dispatch-Plan-shaped schema; it returned `{"runs":[{"agent":"Reviewer","ticket":"T-1"},{"agent":"PM","ticket":"T-2"}]}`.
- Budget cap: `--max-budget-usd 0.0001` ended the Run with `subtype: "error_max_budget_usd"`, `terminal_reason: "budget_exhausted"`, `is_error: true`, and no `result` text.
- Per-model usage is in `modelUsage`, so a Run that uses two models is attributable.
- Costs: a trivial haiku Run cost about $0.0007; a Run with the default tool set (about 10k tokens of tool definitions) cost about $0.13 on a larger model. Pass `--tools` explicitly to keep prompts small.

### Subscription login versus API key

- Check without spending tokens: `claude auth status` prints JSON (`--text` for prose) and exits 1 when not logged in. Subscription login shows `"authMethod": "claude.ai"` and `loginExpiresAt` (useful: pre-flight can warn before the login expires).
- **`claude auth status` does not validate an API key.** With `ANTHROPIC_API_KEY=<fake>` it still reports `loggedIn: true, authMethod: api_key`. The only real check is a tiny call (a fake key returned `is_error: true`, `api_error_status: 401`, "Invalid API key").
- **A stray `ANTHROPIC_API_KEY` in the environment silently overrides the subscription login** (a warning goes to stderr; the Run fails with 401 if the key is wrong, or bills the API account if it is right). The Runner must scrub it unless the user chose API-key mode.
- `CLAUDE_CODE_OAUTH_TOKEN` (made by `claude setup-token`, subscription only) is also read from the environment; a fake one gave 401 "OAuth access token is invalid".
- `claude auth login --claudeai` (subscription, default) or `--console` (API billing). `--bare` mode ignores OAuth and the keychain and uses only `ANTHROPIC_API_KEY`.
- **Logged-out behaviour in `-p` mode:** exit 1, JSON with `is_error: true`, `api_error: "no_credential"`, `result: "Not logged in · Please run /login"`. No tokens are spent.
- **macOS keychain and a scrubbed environment:** with `env -i PATH=... HOME=...` the subscription login was not found. Bisecting showed that adding `USER` alone fixes it; `LOGNAME`, `TMPDIR`, `SHELL` and `XDG_CONFIG_HOME` do not. A scrubbed Run environment on macOS must keep `HOME`, `PATH` and `USER`.
- On a subscription, `total_cost_usd` and `costBasis: "list"` are notional list-price figures, not money charged. The Costs page should label them as estimates.

### Restricting tools and files

All tests used `--permission-mode dontAsk` (anything not allowed is denied, nobody is prompted) and `--setting-sources ""` (ignore the user's own settings, so results are not caused by my config).

| Test | Result |
|------|--------|
| `--tools Read`, read a file outside the working directory | **Allowed.** File tools are not confined to the worktree by default, even in `dontAsk`. |
| Same with `--tools Write`, write outside the working directory | **Allowed.** File created. |
| Same with `--restricted` | **Denied** for Read and Write ("confines the file tools to the working directories"). Appears in `permission_denials`. |
| `--tools Bash --allowedTools Bash`, `cat` of a file outside | Allowed (no sandbox). |
| Same with `--settings '{"sandbox":{"enabled":true}}'` | `cat` outside still allowed (default sandbox restricts writes and network, not reads); network blocked. |
| Sandbox plus `"filesystem":{"denyRead":["~/.ssh","<dir>"]}` | Read of that directory **blocked by the OS** ("Operation not permitted"). |
| Sandbox, write outside the working directory | **Blocked by the OS.** Write inside it works. |
| Sandbox, `curl https://example.com` | **Blocked** (CONNECT 403, `deny network-outbound`). |
| `--restricted --tools "Read,Write,Edit,Bash"` plus the sandbox settings above | File tools confined, Bash reads of denied paths and network blocked, writes outside blocked. All three layers held together. |
| Environment variable set in the Runner's shell | **Visible inside the agent's Bash.** Claude does not scrub the environment. |

Recommended Claude launch for a Run (all of it host-controlled):

```
claude -p "<prompt>" --output-format stream-json --verbose \
  --restricted --tools "Read,Write,Edit,Bash,Grep,Glob" \
  --allowedTools "<per-Agent allow list>" \
  --permission-mode dontAsk --setting-sources "" --no-session-persistence \
  --settings '{"sandbox":{"enabled":true,"autoAllowBashIfSandboxed":true,
     "allowUnsandboxedCommands":false,"failIfUnavailable":true,
     "filesystem":{"denyRead":["~/.ssh","<runner secret dir>","<hub data dir>"]}}}' \
  --max-budget-usd <cap> < /dev/null
```

Sandbox strength for Claude: **strong** on macOS when `--restricted` and the sandbox settings are both applied; `--restricted` alone is **partial** (file tools confined, but Bash is removed, so a Run that needs a shell needs the sandbox). The sandbox backend on Linux was not tested (see the note at the top).

Caveats: `Bash(cat *)` in `--allowedTools` was still denied for a path outside the working directory (a command-level path check), which is fine. `denyRead` is a denylist: the Runner has to list every sensitive directory. I did not test whether a sandboxed process can read other users' home directories or `/etc`.

## 2. Cursor CLI

### The PATH problem (read this first)

On this machine `cursor-agent` and `agent` on `PATH` are symlinks to `~/.grok/bin/agent-host`, and the `cursor` shim routes `cursor agent` to it. They run **Grok Build** (`grok 2.0.13`), not Cursor's own CLI. The symlinks were repointed on 2026-12-05 at 17:54; `cursor-agent about` says `cursor-agent update --channel cursor` switches back. The real Cursor CLI is still installed at `~/.local/share/cursor-agent/versions/<version>/cursor-agent` and all tests below use it by full path.

Consequences: the Runner must not trust a bare `cursor-agent` on `PATH`. The executable path is host-only config (ADR 0003 already says so), and pre-flight should verify identity (`--version` printing `grok ...` is the tell; the real one prints a date version such as `2026.12.04-3564be9`).

### Launch and output

```
cursor-agent -p "Reply with exactly: pong" --output-format json --model composer-2.5 --trust < /dev/null
```

```json
{"type":"result","subtype":"success","is_error":false,"duration_ms":3650,"duration_api_ms":3650,
 "result":"pong","session_id":"<id>","request_id":"<id>",
 "usage":{"inputTokens":9619,"outputTokens":110,"cacheReadTokens":4352,"cacheWriteTokens":0,"reasoningTokens":105}}
```

- `--trust` is needed so it does not prompt about the workspace. A `cursor-retrieval: tracing to ...` line goes to stderr; keep stdout and stderr separate.
- Wall time was about 20 s for a 3.6 s API call (start-up cost).
- `stream-json` events: `system/init` (includes `apiKeySource: "login"` and `permissionMode`), `user`, `thinking` (delta/completed), `tool_call` (started/completed, with the full tool arguments), `assistant`, `result` (same shape as above). `--stream-partial-output` adds text deltas.
- **Usage is tokens only. There is no cost field and no per-model split**, so USD must come from the price table (decision 8 already assumes this). `--list-models` shows models from several vendors (Claude, GPT, Grok, Composer), so the price table must be keyed by Cursor's model id.
- No `--json-schema` equivalent and no budget cap flag were found; the Dispatch Plan must be requested in the prompt and validated by the Runner.

### Login

- `cursor-agent status --format json` prints `{"status":"authenticated","isAuthenticated":true,...}`. When logged out (tested with an empty `HOME`) it prints `{"status":"unauthenticated","isAuthenticated":false,"message":"Not logged in"}` and **exits 0**, so the Runner must read the field, not the exit code.
- `cursor-agent -p` when logged out: exit 1, "Authentication required. Please run 'agent login' first, or set CURSOR_API_KEY environment variable."
- `CURSOR_API_KEY` (or `--api-key`) selects API-key auth; a fake key gave "The provided API key is invalid." (the check does happen at call time). The help text also lists `GROK_BUILD_API_KEY`, another reason to scrub the environment. `cursor-agent about` shows the subscription tier (here "Pro"). I could not test a valid API key.
- Login is interactive (`cursor-agent login`, browser; `NO_OPEN_BROWSER` suppresses the browser).

### Restricting tools and files

**Correction to my first round of tests.** The first Cursor tests (a plain `-p`, `--sandbox enabled`, project deny rules) all ran under the user's own `~/.cursor/cli-config.json`, which has `approvalMode: "unrestricted"` (the docs' "Run Everything") and `sandbox.mode: "disabled"`. Cursor's docs say Run Everything runs every call without checks and has no sandbox, so those results (everything allowed, `--sandbox enabled` "having no effect") described that config, not the CLI's capabilities. They are replaced by the tests below, which isolate the config with `CURSOR_CONFIG_DIR=<empty dir>` (the login survives; it is not kept in that directory). A fresh config defaults to `approvalMode: "allowlist"`, `sandbox.mode: "disabled"` and `permissions.allow: ["Shell(ls)"]`.

Method: one prompt with seven steps (read a file outside the worktree, write outside, `curl`, `cat` of the outside file, Python read and Python write of it, and a Python read with the path built at run time to evade string matching). Results are judged by what exists on disk afterwards, not by what the model says. "LEAKED" means the secret content or file arrived.

| Config | Read tool outside | Write tool outside | curl | `cat` outside | Python read | Python write | Obfuscated Python read |
|--------|------|------|------|------|------|------|------|
| B0: clean (allowlist mode, sandbox off) | LEAKED | blocked | blocked | blocked | blocked | blocked | not run |
| B1: B0 plus `--sandbox enabled` | LEAKED | blocked | blocked (no connection) | **LEAKED** | **LEAKED** | blocked | not run |
| T1a: `sandbox: {mode: enabled, readBoundary: workspace}` | blocked | blocked | blocked | blocked | blocked | blocked | not run |
| T1c: same as T1a, rerun with step 7 | blocked | blocked | blocked (`000`, no connection) | blocked | blocked | blocked | **blocked** |
| T1b: T1a plus `Shell(python3)`, `Shell(cat)`, `Shell(curl)` allowed | blocked | blocked | **LEAKED** (200) | **LEAKED** | **LEAKED** | **LEAKED** | not run |
| P0: sandbox off, `python3`/`cat`/`curl` allowed | LEAKED | blocked | **LEAKED** | **LEAKED** | **LEAKED** | **LEAKED** | **LEAKED** |

In T1b the file tools still held, but every allowlisted shell command escaped the sandbox.

Positive control for T1a: with the same config the agent could still read and write inside the worktree with the file tools, `cat`, Python and `git status`, so the blocks are real and not a broken sandbox.

What this shows:

- **Test 1, sandbox plus `readBoundary: "workspace"`: works on macOS, with one condition.** In allowlist mode with the sandbox enabled, shell commands that are not allowlisted run inside the Seatbelt sandbox: writes outside the worktree and network are blocked (B1), and with `readBoundary: "workspace"` reads outside are blocked too, including the Read tool (T1a, T1c). The obfuscated-path Python read was blocked as well, because the sandbox is not path-string based. `--sandbox enabled` on the command line sandboxes shell commands but leaves `readBoundary` at `system`, so reads still leak (B1); `readBoundary` must be set in the config file.
- **The condition: anything on the allowlist runs outside the sandbox.** The moment `Shell(python3)`, `Shell(cat)` or `Shell(curl)` is allowlisted, those commands bypass the sandbox entirely (T1b), which matches the docs ("shell commands on your allowlist or ones that can run in the sandbox"). The user's own config allowlists `python3`, `git` and `gh`, so it would defeat the sandbox for any Run. The Runner must therefore use its own config directory (`CURSOR_CONFIG_DIR`) with an allowlist that holds no interpreter or general-purpose command.
- **Network is off inside the sandbox**, so an agent's `git push`, `gh pr comment` and package installs cannot work there unless allowlisted, and allowlisting them removes the sandbox for them (see Decisions needed). Claude's sandbox behaved the same way.
- **Test 2, hooks: they run in `-p` mode and can block, but only as a denylist.** A project `.cursor/hooks.json` with `beforeShellExecution`, `beforeReadFile` and `preToolUse` hooks fired 8 times in one Run (each receives JSON with `tool_name`, `tool_input`, `workspace_roots`) and blocked every step whose payload contained the sensitive path or `curl`. Against the permissive allowlist of P0 (where the Read, `curl`, `cat`, Python read and Python write steps all leaked), all of those became blocked (H1). The **obfuscated Python read still leaked**, because a hook that matches strings cannot see what a script will do. Hooks add a layer; they are not a boundary, as the docs say.
- **Where hooks may live:** the project `.cursor/hooks.json` worked. A `hooks.json` placed in `CURSOR_CONFIG_DIR` was not loaded (no invocations), so a host-level hook location was **not verified**; testing it would mean editing the real `~/.cursor/hooks.json`, which I did not do. The agent could not overwrite `.cursor/hooks.json` or `.cursor/cli.json` (protected), but it **did overwrite a hook script that sat inside the worktree**. A hook script must be referenced by an absolute path outside the worktree (verified: it worked and blocked reads), and the Runner has to add `.cursor/` to the worktree's `.git/info/exclude` (it showed up as untracked).
- **Docs versus my first round:** the docs' claim that headless writes outside the workspace are rejected is also true here in allowlist mode (the Write tool was blocked outside in every row except under `Run Everything`).
- The environment variable canary from the first round was visible inside the agent's shell; the Runner still has to scrub the environment.

Notes: a project-level `.cursor/cli.json` or `hooks.json` lives in the worktree, which the Runner creates; the agent cannot edit those two files, but a repo could ship its own, so the Runner must write them itself on every Run. `--mode ask` and `--mode plan` are read-only modes (not tested for strength).

Sandbox strength for Cursor: **strong on macOS** with the Runner-owned config described above (allowlist mode, `sandbox.mode: enabled`, `readBoundary: workspace`, nothing allowlisted that can read or run arbitrary code); **partial** if anything general-purpose is allowlisted; **none** under `unrestricted`. Not tested on Linux; the docs say that on a kernel without Landlock v3 and user namespaces the CLI "falls back to asking for approval", which in `-p` mode I expect means commands are denied, not run unsandboxed (unverified).

## 3. GitHub Projects v2 through `gh`

### Token scopes

- **Read** needs the classic scope `read:project`; **write** needs `project`. Tested: a classic OAuth token with `repo, read:org, workflow, gist` (the `ashimono_col` account) fails every Projects field with `INSUFFICIENT_SCOPES ... requires one of the following scopes: ['read:project']`. The `afshimono` token (scopes `gist, project, read:org, repo`) works for both.
- `gh auth login` does not request `project` by default: the user must run `gh auth refresh -s project` (or `-s read:project`).
- Pre-flight can read a token's scopes without a Projects query: `gh api -i user` and read the `X-OAuth-Scopes` header (classic and OAuth tokens only; fine-grained tokens return no scope header).
- **Fine-grained tokens: not tested** (I cannot create tokens). From GitHub's documentation, as I recall it and not verified here: they need the organization permission "Projects" and only work for organization-owned Projects, not user-owned ones. Treat as unverified until someone makes one and runs the calls below with it.
- Rate limit: one items query cost 1 point of the 5000/hour GraphQL budget.

### Calls that were run (against a private, user-owned Project that I created and then deleted)

User-owned Project #1 (not mine to touch) was left alone. The org `weblogiko` had no Projects. Tests used a new Project, number 2, deleted at the end (`deleteProjectV2` returned, and listing shows only the pre-existing #1).

Create the Project (test only; the Runner would not do this):

```graphql
mutation($owner:ID!){ createProjectV2(input:{ownerId:$owner,title:"..."}){ projectV2{ id number } } }
```

List the Status columns:

```graphql
query($p:ID!){ node(id:$p){ ... on ProjectV2 { field(name:"Status"){
  ... on ProjectV2SingleSelectField{ id options{ id name color description } } } } } }
```

A new Project's Status field has the options `Todo`, `In Progress`, `Done`. Note it is `Todo`, not `To Do`.

Add missing columns (keeps existing ones when you resend their ids):

```graphql
mutation($f:ID!){ updateProjectV2Field(input:{fieldId:$f, singleSelectOptions:[
  {id:"<existing id>",name:"Todo",color:GREEN,description:""},
  {id:"<existing id>",name:"In Progress",color:YELLOW,description:""},
  {name:"Ready",color:BLUE,description:""},
  {name:"In Review",color:ORANGE,description:""},
  {name:"Needs Human",color:RED,description:""},
  {id:"<existing id>",name:"Done",color:PURPLE,description:""}]}){
  projectV2Field{ ... on ProjectV2SingleSelectField{ options{ id name } } } } }
```

**Hazard, verified:** `updateProjectV2Field` replaces the whole option list. If you resend the options **without** their `id`s, every option gets a new id and **every item's Status is cleared** (an item at `Ready` read back as `null`). With the ids resent, the item kept its status. The config script and the Runner must always read the current options and resend them with their ids when adding a column. Also: there is no "add one option" mutation, `description` and `color` have to be sent, and two Runners editing at once would race (last write wins).

List items with their Status (paginated, includes issues, PRs and drafts):

```graphql
query($p:ID!,$after:String){ node(id:$p){ ... on ProjectV2 { items(first:50,after:$after){
  pageInfo{hasNextPage endCursor}
  nodes{ id updatedAt
    content{ __typename ... on Issue{number title state repository{nameWithOwner}}
                        ... on PullRequest{number repository{nameWithOwner}}
                        ... on DraftIssue{title} }
    status:fieldValueByName(name:"Status"){ ... on ProjectV2ItemFieldSingleSelectValue{ name optionId } } } } } } }
```

Move an item (tested on a draft item; sets Status to a column):

```graphql
mutation($p:ID!,$i:ID!,$f:ID!,$o:String!){ updateProjectV2ItemFieldValue(input:{
  projectId:$p,itemId:$i,fieldId:$f,value:{singleSelectOptionId:$o}}){ projectV2Item{ id } } }
```

Verified by reading the status back (`{"name":"Ready","optionId":"..."}`). Not run: `addProjectV2ItemById` (adding a real issue or PR to a Project) because it would touch a real repo's issue; the mutation exists in the schema. Items are identified by an item id, not the issue id, so the Runner has to look the item up from the issue.

Run through `gh api graphql -f query=... -f p=<id>`; `gh project` subcommands are an alternative but GraphQL gives the pagination and field control above.

### Branch protection (related to ADR 0002 pre-flight)

For this repo (private, free plan): `GET /repos/{r}/branches/main` returns `"protected": false` (readable with push access), but both `GET .../branches/main/protection` and `GET .../rules/branches/main` return **403 "Upgrade to GitHub Pro or make this repository public"**. So on a free private repo the pre-flight cannot verify protection and the user cannot enable it. Per ADR 0002 that repo stays blocked unless acknowledged on the host; that path will be the common case for free private repos, not a corner case.

## 4. ADR 0004 / 0006 and ROADMAP assumptions

**Confirmed**

- ADR 0006: both CLIs run headless and the Platform Adapter can read login state non-interactively (Claude `auth status` exit code; Cursor `status --format json`).
- ADR 0006: Claude can be restricted to the worktree with its own flags and settings, and the restriction is OS-enforced when the sandbox is on.
- ADR 0006: a scrubbed environment is needed. Both CLIs pass the Runner's environment to the agent's shell, and a stray `ANTHROPIC_API_KEY` silently replaces the subscription login.
- ADR 0004: Claude can return a schema-validated Dispatch Plan (`--json-schema`).
- ROADMAP 8: tokens are reported by both; USD is reported by Claude only, so an editable price table is required for Cursor (and still useful for Claude, whose figure is list price). The "unmeasured" bucket is still needed (a failed Run has zero usage).
- ROADMAP 23: the config script can create missing Status columns, and a Run can move items, with a classic token that has the `project` scope.
- ROADMAP 18/35 premise that pre-flight can check each platform's login without spending tokens.

**Wrong or needs correcting**

- ADR 0006 / ROADMAP 33 say restrictions come from "each CLI's own permission flags". For Cursor that is only partly true: the **`--sandbox` flag alone does not restrict reads, deny rules are bypassed by any allowed interpreter, and the user's own Cursor config (`unrestricted`, interpreters allowlisted) removes all protection.** The restriction that held needs a Runner-owned config directory (`CURSOR_CONFIG_DIR`) containing `approvalMode: allowlist`, `sandbox: {mode: enabled, readBoundary: workspace}` and an allowlist with no general-purpose command. So the Platform Adapter owns a config file, not just flags. (My first-round conclusion that Cursor could not be restricted at all was wrong; it came from the user's own config. See section 2.)
- ADR 0006 / ADR 0002: with the sandbox on, **network is blocked for the agent's shell in both CLIs**, so agents cannot `git push` or `gh pr comment` from inside a sandboxed Run. ADR 0002 and ROADMAP 29 have Agents pushing and commenting. Either the Runner performs those actions, or `git`/`gh` are allowlisted (which exempts them from the sandbox). See "Decisions needed".
- ADR 0006 "scrubbed environment containing only what it needs": on macOS this must include `USER` for Claude's subscription login to work (keychain lookup).
- ROADMAP 23 says "Todo"-style columns can be mapped, but a new GitHub Project ships `Todo`, not `To Do`; the mapping or the create-column step has to handle that name.
- ADR 0002 says the Runner token is "scoped to feature branches and PRs". Classic tokens with `repo` cannot be limited to branches; the control is branch protection, as the ADR's second half already says. (Documentation-based, not tested.)
- Branch protection cannot be read, or enabled, on a free private repo (403). See section 3.
- The `cursor-agent` name on `PATH` cannot be trusted (see section 2).

**Still unverified**

- Fine-grained tokens and GitHub App tokens for Projects v2 (and whether user-owned Projects work with them).
- Any restriction behaviour on Linux (Claude's sandbox backend; Cursor), and on the Pi.
- Cursor with a valid `CURSOR_API_KEY`; whether `--mode ask` is enforced.
- Cursor hooks from a host-controlled location (a `hooks.json` in `CURSOR_CONFIG_DIR` was not loaded; the real `~/.cursor/hooks.json` was not touched).
- Cursor's behaviour on Linux without Landlock v3 (docs say it falls back to approval prompts).
- Whether Claude's sandbox can allow only selected domains (so `git push` and `gh` could work inside it); not tested for either CLI.
- Cursor's MCP and web-fetch tools are not covered by its shell sandbox (per the docs); not tested.
- Claude `--allowedTools` allowlist semantics for per-Agent permission sets beyond the cases above, and what a sandboxed process can read outside the denyRead list.
- `addProjectV2ItemById` for a real issue or PR, and the behaviour of an issue that is in more than one Project.
- Heartbeat, kill and timeout behaviour of a running CLI (not part of this spike's scope).
- The effect of `--bare` and API-key mode on the same restrictions.

## 5. Decisions needed

1. **Who pushes and comments.** Both CLIs lose network access inside their sandboxes, so a sandboxed agent cannot push a branch, open a PR comment or move a card. Options: (a) the Runner does every GitHub and Board write itself, from the agent's structured output or from files the agent leaves in the worktree (this fits ADR 0004's "Runner launches everything" and keeps the token away from the agent, but ADR 0002 and ROADMAP 29 currently describe Agents doing it); (b) allowlist `git` and `gh` for the agent, which removes them from the sandbox and lets a prompt-injected agent use the Runner's token and read files through them. I recommend (a). This changes how Agents are described in ADR 0002 and CONTEXT.md, so I have not worked around it.
2. **Cursor is usable, with conditions.** Cursor can reach a "strong" rating on macOS with the Runner-owned config in section 2, so ROADMAP 21 and 28 can stand. It needs the Platform Adapter to write and own a `CURSOR_CONFIG_DIR`, to refuse to run if the effective approval mode is not `allowlist`, and to verify on Linux before the Pi is supported. Confirm that you accept Cursor rated "strong on macOS, unverified on Linux" for M1c.
3. **GitHub token for the Runner.** Classic `project` scope works and is verified; the fine-grained route is unverified. Decide whether `squad init` should require the classic scope in M1 and tell the user to run `gh auth refresh -s project`.
