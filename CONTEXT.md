# Agentic Squad

A system that lets a user run a squad of AI agents which monitor project boards and code repositories and carry work from feature request through merged pull request.

## Language

**Runner**:
The local-machine installation that, on each Sweep, fetches new input from Boards and repositories, triages it, and launches the Runs it plans. It owns the user's credentials.
_Avoid_: Worker, client, daemon

**Monitored repo**:
A GitHub repository the Runner watches and works on for the whole squad. It is *pending* when added and becomes *active* only after pre-flight confirms access and default-branch protection; a Board names which monitored repos its Tickets may use.
_Avoid_: Project, source

**Board**:
The project management tool instance (Trello, JIRA or GitHub) that holds Tickets. Together with pull requests, it is the source of truth for the state of work; what is *running* is tracked separately in the Run Ledger.
_Avoid_: Tracker, PM tool, dashboard

**Board Adapter**:
The per-Board-tool code that maps the fixed Stages, Ticket-to-repo links, parent/child links and Ticket-to-PR links onto a tool's native primitives: JIRA links by Ticket ID in branch and PR names, GitHub by the issue's repo, Trello by tag or by text in the Ticket body.
_Avoid_: Connector, integration, driver

**Platform Adapter**:
The per-AI-platform code (Claude, Cursor, later Codex and Gemini) that launches that platform's CLI headlessly, checks its login, reads its usage data, and applies its permission flags. Nothing outside it references a specific CLI.
_Avoid_: Provider, driver, plugin

**Ticket**:
A unit of work on a Board, moved through the pipeline by Agents.
_Avoid_: Issue, card, task

**Stage**:
A step in the fixed pipeline a Ticket passes through (e.g. To Do, Refining, Ready, In Progress, In Review, In QA, Needs Human, Done). Stage names and meanings are fixed by the system; only their mapping onto a Board's real statuses, lists or labels is configurable.
_Avoid_: Status, column, state

**Sweep**:
One scheduled execution of the Runner: it fetches new input from all monitored sources, then triages it (deterministic rules first, a PM Triage Run for the rest). A Sweep with nothing new ends without further work.
_Avoid_: Poll, tick, cycle, job

**Dispatch Plan**:
The PM Triage Run's structured output listing which Agent should run on which Ticket or pull request, with dependencies and reasons. The Runner validates it and launches the Runs.
_Avoid_: Task list, assignment, orchestration

**Agent**:
A role (prompt, permitted actions, the Stages it acts on) bound to an AI platform. Product Owner, PM, Architect and QA are Agents. Implementation and Reviewer Agents are language-specific: each stack (e.g. Python, Rust) has its own Implementation Agent and its own Reviewer Agent, with a prompt written in that stack's specific vocabulary.
_Avoid_: Bot, worker

**Stack**:
A language or tool family that a repo is written in and that has its own Implementation and Reviewer Agents. v1 stacks: Go, Python, JavaScript (covering Node.js, TypeScript, React and SvelteKit), Rust, Java, C++, C#, OpenTofu. Each monitored repo, or directory within one, declares its Stack.
_Avoid_: Language, profile, tech

**PM**:
The Agent that triages each Sweep's new input into a Dispatch Plan (a *Triage Run*) and owns Tickets in To Do (a *Card Run*): it either handles a small Ticket itself, or creates child Tickets (for the Product Owner, Architect, or per-repo implementation) and links them to the parent.
_Avoid_: Manager, project manager, planner, orchestrator

**Product Owner**:
The Agent that refines a Ticket into a finished one by asking questions and writing acceptance criteria. It never moves a Ticket to Ready; only a human does.
_Avoid_: PO bot, analyst

**Architect**:
An Agent that keeps track of each monitored repo's documentation and judges whether proposed solutions make sense against it. It works with the Product Owner and PM while Tickets are being created and their solutions defined.
_Avoid_: Tech lead, designer

**PR Trail**:
The comments on a pull request, in which the Implementation, Reviewer and Architect Agents record every action, including agreement (with reasons) and questions, so a fresh run has all the context it needs. The Architect's entries are gates on change requests: go with an accepted list, or no go with reasons.
_Avoid_: PR history, PR log

**Needs-human**:
The state of a Ticket an Agent has stopped on. The card is in Needs Human and a comment says why and what a human must decide. A failed PM Card Run is this state, and that comment carries the error. Agents ignore the Ticket until a human removes it. A Sweep that sees the card there closes that Ticket's failure streak, so a later Run starts at attempt 1. A Ticket still in To Do is not in this state: the PM reads it on every Sweep.
_Avoid_: Blocked, stuck, escalated

**Waiting-for-reply**:
The lighter state of a Ticket where an Agent has asked a question; it becomes eligible again once a human comment follows the question.
_Avoid_: Pending, on hold

**Run**:
One execution of an Agent against a Ticket or pull request, from start to exit.
_Avoid_: Job, session, execution

**Run Ledger**:
The Hub-held record of which Runs are in progress and the history of past Runs, written by the Runner through the Hub's API. The PM's Triage Run reads it, together with the Board and pull requests, to decide what is new and what is already being handled.
_Avoid_: Agent registry, run log, state store

**Hub**:
The central server and UI, reachable only on the local network, that receives activity and usage reports from the Runner and is where operators edit most configuration. It never runs Agents.
_Avoid_: Backend, control plane, dashboard (as a noun for the server)

**Operator**:
A Hub user allowed to edit configuration (not host-only settings), in addition to viewing. Users who can only view are Viewers.
_Avoid_: Admin, owner
