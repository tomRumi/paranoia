# How Paranoia works

The README explains the concepts and [`architecture.md`](architecture.md) the parts and the trust boundaries. This page says what Paranoia does today, mechanism by mechanism, and what it does not do, so that nobody has to work it out from the code again. Each section names the code that decides. When this page and the code differ, the code is right and this page has a defect.

## Workflow graph

A workflow is a graph with eight node kinds (`pkg/graph/graph.go`): `trigger`, `stage`, `agent`, `gate`, `condition`, `connector`, `consult` and `notify`.

- **One line, with ways back.** A node has one `next` edge. The path splits only at a condition (on the verdict of an earlier run), at a gate (approve goes on, send back takes the `back` edge) and at a connector step, whose `back` edge is taken on a red CI or a conflict.
- **Rounds.** `back` and `loop` edges are counted. Past the project's "Review rounds" setting the card is Blocked and the owner is asked whether to go on. An empty setting means no limit.
- **Versions.** A saved version never changes. A card keeps the version it was placed with.
- **Checked when saved** (`pkg/graph/validate.go`): every node can be reached and leads to an end; a gate names its evidence and an approver that does no writing in the same stage; a publish step has a gate, a restore point and a live check around it. A step marked "Only when the project has a site" (the software templates' Live check) is skipped, with a line in the card's history, where the project names no web address. A workflow a project already uses is not changed: tick the box in a new version of it. The graph is also checked against every project that uses it.
- **Fixes go to Implement** (the software templates, `seed/graphs/software.json` and `software-full.json`). A bug from QA and a send-back at Publish go to Implement, not through the Build stage (so does a tester's pass without a QA report, which the Publish gate sends back by itself): the approval of the proposal stands, and Check result, the Build gate and QA run again. A card that the owner places by hand straight into QA skips the proposal by the owner's own choice: its bug goes to Implement without one, and its result is still reviewed and tested after every change. In a copy of these templates where Build has a slot limit and QA has none, those two edges let a card work in Build without taking a slot: give QA a slot, or point the edges back at the stage.
- **Not there:** parallel branches, sub-workflows, and steps that run a script. The connector actions are `publish` and `checks` ("Wait for CI", in the software workflows after Implement). `consult` and `notify` are drawn and checked, but the engine does not run them.

## Cards, subtasks and order

- **Subtasks.** An agent with the permission can split its card with `create_card` and `subtask` (`pkg/broker/factory.go`). At a stage set to wait for children, the children are placed in order after the gate and the parent waits. When the last child is Done the parent goes straight to Done, without its remaining steps (`pkg/engine/subtasks.go`).
- **Limits.** There is a limit on running agents (3 at once by default for the whole box, and one per project), a work-in-progress limit for stages that have it, and a pause switch. A card over a limit waits and starts by itself later (`pkg/engine/run.go`, `transition.go`).
- **Order.** A card's priority (high, normal, low) counts in two places. A free agent slot and a free work-in-progress place go to the waiting card with the higher priority, and cards of equal priority go by waiting time, the longest first (`pkg/engine/priority.go`). The Backlog lists higher priority first, newest first within a priority; the other columns list newest first. A running card is never stopped, and a card in the Backlog is not started, because of a priority. A subtask does not inherit its parent's priority.
- **Not there:** dependencies between cards other than parent and child, and a limit on open merge requests or on what waits for the owner.

## Gates and evidence

- **Who decides.** A gate is decided by the owner, by a reviewer's run, or by the verdict of an earlier run. Only the owner role may approve, send back, decide or restore (`pkg/engine/transition.go`, `commands.go`). No agent working a card has a tool that moves it. The deputy-owner can start, move back, block, unblock and re-run a card where the project's workflow ticks that move for it (Who may move what, `/workflows/<name>/moves`); it never moves a card over a gate that has not passed or to Done, and not while a question or a restore waits for the owner (`pkg/engine/delegated.go`).
- **Evidence first.** Before a gate decides, the engine looks for the evidence the workflow asks for: screenshots, a diff, a report, a link, the reviewer's own check, a restore point. The check is a database query over what the product recorded; no model judges it (`pkg/evidence/evidence.go`). A diff counts only if the product's own record of the change shows one.
- **Independence.** An agent that wrote on a card cannot approve it; such an approval Blocks the card. A reviewer's own check counts only from its own session; a reviewer that approves without it is asked once to look, then the card is Blocked.
- **Acceptance criteria.** A card is Done only when it has at least one criterion, every criterion has been graded as passed, and no Decision is open.
- **Tester.** On a web project a pass needs two real screenshots and the target's own health, measured when the pass is given; on a files project, the product's diff and a recorded command that ended well (`pkg/proof`, `pkg/visitor`). No other kind of proof is built, and a project that declares none has every pass refused.

## Publishing, CI and the code host

What the publish step does depends on the project's connector (`pkg/engine/connector.go`). In both cases a restore point older than the limit (60 minutes by default) is taken again first.

**A project with a code host**

- **CI runs before the review** (`pkg/engine/checks.go`). After Implement, the `checks` step brings the base branch into the card's branch, pushes it, opens the merge request and waits for the CI of exactly that commit, with no agent running. Green, or no CI at all, goes on to the review. So reviewer, tester and owner are asked only about a commit that is green.
- **The way back.** A red CI or a conflict with the base branch wakes the same engineer in the same session. `delta.md` names the failing check, its link, the commit and the end of the job's log (100 lines, at most 8,000 bytes), or the conflicting files. The same text is kept on the card as `ci_run` evidence. Each time counts one round, as a send-back does.
- **Waiting.** A CI that is not finished, or a code host that does not answer, is looked at again later: no round, no used attempt. A cancelled or skipped check with nothing failed also waits, and one Inbox notice links to it so that somebody re-runs it.
- **The log on Forgejo.** Forgejo's API gives no job log, so the failing job posts the end of its log as a comment on the merge request, with the job's own token (`ci/cardlog`), and only a comment of the Actions user is read. A project whose workflow posts none gives the engineer the check and the link only. GitHub's job log is read over its API.
- **Only what was reviewed and tested is merged** (`pkg/engine/judged.go`). The commit a run was given in `/work` is kept when the run starts; a run whose `/work` is not the branch's head has seen nothing. Before it merges, Publish compares the branch with the commits the checking steps (review, test, gate) passed. Anything else on it, except a merge of the base branch with nothing added by hand, merges nothing: the card goes back to the code check, the passed approvals no longer count, and the card names the commits. The merge call names the head it looked at, so a commit pushed in between is refused by the code host. The owner, and only the owner, may instead publish the shown head without another round, on the card and with a reason, which is kept as a Decision.
- **Publish** does the same update and wait first, then merges only when the CI of the head is green, or when neither the project nor the base branch requires a check and none ran (`pkg/connector/code.go`). If the base branch moved on since the review and the update is clean and green, it merges without asking again. A conflict or a red CI goes back to the engineer, with the conflicting files named, and through review and the gates again. The card's history says which commit of the base branch was brought in; the update adds only that branch's commits. A change to a protected path is merged by the owner in the code host; the card goes on by itself afterwards.
- **One card at a time** (`pkg/engine/publishqueue.go`). Cards of a code project publish one after the other, in the order they arrived at Publish; the others say which card they wait for. A card that waits for a person, or left Publish, gives up its turn. A merge refused because the base branch moved is never the card's failure: its branch is brought up to date again and waits for its checks.
- **A refused merge Blocks the card**, with the reason, and so does a card branch that moved both on the code host and on the box. A workflow without a back edge from these steps Blocks on a red CI or a conflict too. Re-run repeats the step.
- **This repository's card check** is the job `quick` of `.forgejo/workflows/smoke.yml`, for branches `card/*`: `ci/quick.sh` and the tests of the touched packages and of what imports them (`ci/card-check.sh`). The full gates run on the bundle as before. A test that cannot run in the job is listed as not run.
- **The webhook** of the bundled Forgejo only makes a waiting card look again at once. It never causes a merge.
- **Not there:** comments on a merge request do not reach an agent.

**Any other target, such as a website**

- The connector is asked first whether this publish was already applied, then it publishes, and the target's health is compared before and after.
- If the target does not work afterwards, or the live check fails, the owner decides: restore or keep.
- If nobody can tell whether the publish was applied, it is never repeated by itself: the live check looks, then the owner decides.

## What starts work

- The owner places a card. An agent or the deputy-owner can add a card to a Backlog.
- **Schedules** start a deputy-owner chat turn: every N hours, daily, or weekly, in UTC (`pkg/schedule`). They do not place cards.
- **Chat** with any agent is a run without a card. When the owner starts a session, it can be made about one project; that is chosen then and never changes (`pkg/chat/sessions.go`).
  - Such a session works by the project's instructions and in the project's environment, without the secret files that only a card's read-write run gets. It gets no open web, and the owner is asked before it writes, as after open web (`cmd/ao/walls.go`).
  - The agent reaches none of the project's tool servers by itself. It asks for one, with a reason, and the owner allows it with one click, per server and per session. After an answer from the researcher one more click confirms the allowed servers. The list at the top of the session has **Take back**, which counts from the next call on (`pkg/chat/access.go`).
  - A login the owner types into such a request is kept in the vault for this session alone, unless the owner keeps it for the project. When the session ends (by hand, or after the time without a message set on the Limits page) every access is closed and the logins typed for it are destroyed (`pkg/chat/end.go`).
  - Archiving or deleting the project ends its sessions; both wait while research of such a session is running (`pkg/provision/lifecycle.go`).
- **Not there:** cards made from an issue tracker, mail or a general webhook.

## What an agent is given

Everything is composed from the database for each run (`pkg/render`):

| File | Content |
|---|---|
| `role.md` | Project goals, common rules, the agent's instructions, the project's instructions (at most 100 KB) |
| `ready.md` | What it may read and write, tools, skills, recalled memory, the rules and verdict words of this step |
| `history.md` | The card, its criteria and grades, the last 60 history rows, the last 10 runs with verdict and summary |
| `delta.md` | On a later wake: what changed since this agent's last run, send-back reasons and answers included |
| `report-*.md` | Each agent's latest report and reviewer check on the card |
| `run-*.md`, `history-*.md`, `criterion-*.md` | The whole text of a line that `history.md` or `delta.md` shortens; the line names the file |

After a red CI or a conflict, the engineer's next run also gets the check, the commit and the log or files in a block of their own, quoted as data. A reviewer or tester is told which CI run of which commit was green, what it tested, and that those tests need not be run again on that commit (`pkg/render/ci.go`).

`/work` holds the agent's own clone of the project. In a run without a card (a chat, a check) it holds the project named under "Source it reads" on the deputy-owner's page, read-only, or nothing. A later wake of the same agent on the same card continues its session: the workspace, with the files and the harness session, is kept per card and per agent until the card is Done (a subtask's until its parent is Done) and is wiped 14 days later (`pkg/launcher/trash.go`). Its build caches are deleted as soon as the card is Done (`pkg/launcher/caches.go`). A project may name cache folders that its runs share read-only as a base, each agent writing only its own layer on top ([`environment.md`](environment.md#build-caches), `pkg/basecache`). When the card is Done and merged (the publish recorded a merge commit and no run that may write started after it), every `.git` directory in its workspaces is deleted once they are in trash, in `/work` and `/state` alike; the files, notes and sessions stay (`pkg/launcher/gitdirs.go`). The clone itself holds one pack of its own and borrows nothing from the project's repository; after a run that may write, only the commits that repository does not have are handed to it (`ops/git/gitsync.sh`). If a session cannot be resumed, the harness starts a new one and the card says so. The run page shows what was given and what the harness says it received. **Not there:** a search index of the code; agents search the files with their own tools.

## Memory

Memory is optional and needs harness-memory (`pkg/memory`).

- **Three places:** the project's notes, the agent's own notebook, and shared facts that runs only read.
- **Project notes start unverified**, with the agent as author, until the owner verifies or retires them on the Memory page. An agent's own notebook takes its notes at once.
- **At the start of a run** the first 400 characters of the card's title and text are looked up, and up to 2,500 characters of hits per memory server go into `ready.md`.
- **Not there:** nothing is learned by itself from send-backs, verdicts or failed gates. A note exists because an agent or the owner wrote it, or because it is one of the default notes that ship with the product.

## Isolation

Each run is a new rootless container with its own network, a read-only root and no capabilities. It reaches the internet only through the proxy and only the hosts on its list; the never list comes first. Agents hold no code host token. Details and limits: [`architecture.md`](architecture.md). Two runs can use the same port, because each has its own network. **Not there:** a service container beside a run, and a way for the owner to open the app a run has started.

## When something fails

- **Position** is a database row, and each step is one transaction. An attempt is counted before the work starts, and after three failed attempts the card is Blocked with the reason (`pkg/engine/engine.go`).
- **Lost wakes** cost seconds: the engine also looks every 5 seconds.
- **Hung runs** end after a time without progress (30 minutes by default) or at a maximum age (6 hours by default). Turns, tokens and spending have no limit unless an agent's own turn limit is set (`pkg/progress`).
- **Causes are kept apart** (`pkg/engine/classify.go`): a harness error or a container that was stopped from outside or never started is retried as often as the step allows; a container that vanished, ran out of memory, or failed to sign in Blocks the card at once; a provider's limit makes the card wait (5 minutes by default), a missing result is asked for once, and a question to the owner frees the agent slot.
- **Outside effects** (publish, restore point) have a keyed row, and the target is asked what happened before a retry.
- **Cleaning up** runs all the time; a card is Done only when what it made is gone.

## Harnesses and models

There are two harnesses, Claude CLI and Pi, plus a scripted one for tests. A harness is a directory with a `run` script, and it is used only if exactly that tree has passed the contract test (`harness/`, `cmd/ao/harness.go`). There are no approval prompts inside a run: the container is the boundary, and questions go through `ask_owner`. Each agent version has one provider and model; there is no fallback to another.

## What the owner sees

- **Inbox:** approvals, decisions, questions, notices and failures. A reason given with a send-back reaches the agent's next run. Alerts can go to the phone.
- **Run page:** log, tool calls, refused network requests, tokens and turns, and the version of every instruction, workflow, environment, image and model used.
- **History** only grows: the database refuses a change or a delete.
- **Card page:** time in each stage and rounds. A card that is slow for its stage raises an alert.
- **Not there:** money spent, sums per card or project, comments on lines of a diff, a preview of the built app, and a replay of an old card with changed instructions.

## Deputy-owner

- **Reads** cards, health, CI, journals and the non-secret columns of the database. It has Paranoia's own source in `/work`, at the running commit, when "Source it reads" is set on its page.
- **Changes** only what the owner has switched on, by class; the classes are off by default (`pkg/domain/config/config.go`, `pkg/deputy/actions`). With "Updates" on it may ask the box to deploy the protected main; with "Scheduled tasks" on it manages its own schedules. It never merges, reads a secret or changes its own agent.
- **Checks** each card that reached Done and raises an alert on a failure. The checks start by themselves, except that on a subscription login (OAuth) the owner must switch that on (`pkg/deputy/watch.go`).
- **Proposes** changes to Paranoia as cards with evidence from real use.
- **Web** questions go to the researcher, whose answers are screened by the model Clef through OpenRouter ([how](architecture.md#the-screen-for-research-answers)). Afterwards the deputy-owner's higher-impact changes wait for the owner, unless the owner allowed them.
