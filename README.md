# Paranoia

Paranoia is a self-hosted orchestrator for AI agents. It runs a kanban board where agents work
cards through a workflow, each agent in its own walled container, while the workflow's gates are
enforced by the system rather than by prompts. You configure it in its web GUI and see what
happened from the board, without reading transcripts.

> Agents get roughly a competent contractor's freedom inside a clearly drawn fence. The system
> enforces the fence. The owner can see what happened without reading transcripts.

That sentence is the spine of the design. Each feature is judged by three questions: does it
widen useful freedom, does it make the fence system-enforced, and does it make what happened
visible?

## Why Paranoia exists
Paranoia is for true autonomous agent orchestration with minimal human intervention at predefined stages. 
It was purpose built for that reason. 
The 3 focus areas are 
- visibility: of what was done, what is in the queue, aka work to be done, and pending decisions as well as past decisions all at a glance.
- security: true agent isolation. An agent cannot fake that a check ran: Paranoia runs the command
  itself and keeps its exit code.
- productivity: paranoia self-learns through the concept of the Deputy Owner agent, which sits outside of projects and has the responsibility and
  the tools to monitor and manage Paranoia as an always on, active DevOps engineer. Every week it reads what sent work back, proposes improvements as cards with their evidence, and
  later says whether they helped; nothing it learns is applied until you take it.

Paranoia tries to balance productivity and security.

It is built for security-minded technical people who know the basics of DevOps: you are at home
with a Linux server, SSH, git, containers and CI, and you want to know what an agent can reach and
where your secrets are. It is not a hosted service, and it does not hide the server from you.

It runs on one Linux host the owner controls.
Gaps observed in other agent orchestration products:

- **Gates were conventions.** When a gate is a sentence in a prompt, agents move their own cards,
  mark their own goals done and skip the reviewer.
- **Wakes got lost.** A card waiting for an agent stayed waiting because nothing woke it.
- **The real state was invisible.** It lived in logs and transcripts, not on the board.
- **Glue grew without end.** Patches, watchdogs and dispatcher scripts piled up and broke on
  upgrades.
- **Isolation was weak.** Agents had access to secrets.

Paranoia answers these with a workflow the system walks, a fresh container per agent run,
credentials held outside the agents, and a board that holds the state.

## How it compares

| | Paranoia | Other tools |
|---|---|---|
| **Who enforces a gate** | The system. Only the engine or the owner moves a card past a gate, the evidence is checked first, and an agent that worked on a card cannot approve it | Microsoft Conductor and Archon have approval steps in a workflow. Paperclip enforces review stages where a task has them; they are optional per task. Hermes has a review column and can require green CI for a pull request, and a card may skip the review. Bernstein can ask for approval before an agent starts and checks before a merge; some checks pass when they are not configured. OpenProject enforces who may move a card, and does not run agents. In Multica, Agent Kanban, Baton and Code Conductor the agent is told the rule. Claude Squad, Emdash and Vibe Kanban leave the decision to the person watching, with approval of single tool calls |
| **What separates the agents** | A new container for every run, with its own network and a list of hosts it may reach. Tool credentials, API keys and code host tokens stay outside it | A git worktree under the user's own account in Agent Orchestrator, Baton, Claude Squad, Code Conductor, Emdash and Vibe Kanban. Containers or sandboxes can be chosen in Archon, Bernstein, Microsoft Conductor, Nimbalyst and Paperclip |
| **After a crash or restart** | The card's position, its waits and its approvals are in the database, and the work goes on. A publish is not repeated blindly | Microsoft Conductor and Archon resume a workflow. Agent Orchestrator and Emdash keep their session state. Symphony rebuilds from the issue tracker and loses what was running or due for a retry. Vibe Kanban loses approvals that were waiting. Baton starts from an empty state |
| **What a run was given** | Every run records the version of each instruction, workflow, environment, image and model, and its page shows what the agent received | Microsoft Conductor keeps a manifest per run, Bernstein a journal, and Archon the model and session of each step |
| **One place for all of it** | The board, a workflow designer with enforced gates, the agents' instructions and models, approvals and runs are in one web GUI | Hermes, Multica and Paperclip have a board and their agents in one GUI, without a workflow graph whose gates the system enforces. Microsoft Conductor and Archon have the workflow and no board |

<sub>As found in December 2026, in the code or documentation of each tool. Hermes, Multica, OpenProject and Paperclip were also used on a real task in October 2026. These tools change quickly; corrections are welcome.</sub>

## Core concepts

- **Project.** A piece of work with its own board, backlog, repository or target system,
  workflow and environment.
- **Workflow.** A graph of stages, agent steps, gates, conditions and connector actions (such as
  "take a restore point" or "publish"). It is edited in a designer and saved in versions. A card
  pins the version it was placed with, so editing a workflow does not change cards already
  under way.
- **Board.** Each project's cards, by stage (for the standard software workflow: Backlog,
  Refinement, Build, QA, Done, Blocked). The Inbox collects what waits for the owner: questions,
  approvals and decisions.
- **Agent.** A role (architect, engineer, reviewer, tester, deputy-owner, researcher, or your own)
  with instructions, skills, a model provider and model, a harness and permissions. Shared rules
  apply to all agents, and a project can add its own. Saving an agent makes a new version; a run
  records the versions it ran with.
- **Defaults.** The agents, the common rules and a set of default memory notes (working rules and
  lessons) ship with Paranoia as a starting point, not as part of the app. They are optional,
  visible and editable in the GUI, and once you save your own version an update never overwrites
  it or brings back a default note you retired. Notes that describe how the app works are not
  defaults, and updates keep them current.
- **Skills.** Text guidance from git repositories, mounted read-only into a run. Skills carry no
  tool access.
- **Environment.** What a project's runs get: an image pinned by digest, limits, the websites
  agents may reach, tool servers, skills and secret files. It is versioned too; a running run
  keeps the version it started with.
- **Deputy-owner.** An agent that runs Paranoia on the owner's behalf: it monitors projects,
  triages the backlog, discusses ideas, sets up projects and runs scheduled tasks. It does not
  write code; changes to Paranoia itself go out as cards. What it may change is grouped into
  classes, each behind an owner switch that is off by default.
- **Researcher.** A read-only agent the deputy-owner asks when it needs the web. It has no tool
  servers, and its only output is an answer, which is security screened for instructions aimed at an AI
  agent before the deputy-owner reads it to avoid prompt injection.
  In a turn that has received research, the deputy-owner's higher-impact writes wait
  for the owner's confirmation unless the owner allowed them.
- **Chat.** The owner can chat with any agent and start a new session at any time.
- **Memory (optional).** Paranoia works without a memory service. Connect harness-memory, a
  separate product, and agents keep notes per project and per agent and share the factory's facts.
  It is attached from the Memory page, or by the deputy-owner once the owner allows it.

How they tie together: a project runs a workflow on its board; each agent step wakes an agent,
configured once and versioned, inside the project's environment; gates decide whether the card
moves on; the deputy-owner watches across projects and proposes changes.

## A container per card per agent

Each time an agent is woken, Paranoia starts a fresh rootless container for it, on its own
internal network, with a read-only root file system and no added privileges. The container is
thrown away after the run. What the agent knows is not.

**The context stays until the card is Done.** Each agent has a workspace of its own on each card:
its files and its conversation. When the reviewer sends the work back, when you answer a question
or when a run is repeated, the same agent wakes in the same conversation, with a note of what
changed since. It does not have to read the project again to remember what it built and why. Each
agent keeps its own: the reviewer remembers its review, not the engineer's thoughts. When the card
is Done, its workspaces are cleared away.

Why this shape:

- **Isolation.** One confused or steered run cannot reach another run, the host, or a system it
  was not given. Its only ways out are a socket to Paranoia's broker and an egress proxy that
  checks the run's own allow-list. A global never list (for example, your production site) is
  checked before any allow.
- **Memory without leftovers.** The conversation and the files carry over; processes, temporary
  files and network access do not.
- **Attribution.** Each run is one agent on one card, so its tool calls, network requests, results
  and evidence belong to that run and are shown on its page.
- **No shared state between agents or cards.** Agents do not share a workspace. Work passes
  between them through git and through the card itself.

## How a card moves

The owner places a card on the board. From then on the **engine** moves it: it wakes the agent of
each step, waits for the run to end, checks the gate, and moves the card forward or back.

- An agent ends its run with a typed result through a tool. An agent at work on a card has no tool that moves it;
  the deputy-owner moves cards only where the owner ticked it, and never past a gate.
- A gate is decided by the owner (in the Inbox), by a reviewer run, or by an earlier verdict.
  Before it passes, the engine checks that the evidence the workflow demands is present, such as
  screenshots, a diff the product recorded, or a restore point.
- Missing evidence or a failed review sends the card back. Too many rounds block it and ask the
  owner whether to continue.
- Approving, sending back, deciding and restoring are for the owner role only.
- Changes to a live system go through a connector, with a restore point first and a health check
  before and after. A failed live check becomes a "restore or keep" decision for the owner.

The point: a gate is a transition only the engine or the owner can make, so it holds even when an
agent misbehaves.

## Balancing security and usability

Maximum security makes agents useless; full freedom is unsafe. Paranoia aims for the middle on
purpose.

- **Freedom inside a fence.** Agents get the read and write access a competent contractor would
  have inside their workspace and allow-list. The fence (gates, network walls, the never list,
  the owner's authority) is enforced by the system, not requested in a prompt.
- **Visibility instead of transcripts.** The board, card history, Inbox and run pages show
  decisions, evidence, tool calls (refused ones included), network requests, and what each run
  was given compared with what was planned.
- **Empower, then watch.** Protection comes from monitoring, attribution, restore points and
  review, not from blocking work. A run is bounded by "no progress for N minutes" and a maximum
  age, both set in the GUI, rather than by turn or token caps.
- **Secrets away from agents where possible.** Secrets are kept in a vault that, of Paranoia's
  processes, only a separate broker process reads. Tool credentials and API keys are added by the broker to the agent's calls
  on the host, so the agent does not hold them. Some credentials, such as secret files you choose
  to give a project, do enter the container.
- **Owner-only switches for anything risky.** What the deputy-owner may change, which agents may
  reach the open web, and other risky settings are switches only the owner sets in the GUI.
- **GUI first.** Settings an admin may change live in the app, in versions, not in files on the
  server, to ensure visibility of what is being set.

What it does not protect against: anyone with root on the host, the owner's own login, the model
provider you choose, data an agent sends to a host its allow-list permits, a secret you put into a
container, or prompt injections a classifier does not recognise. It runs on one host with no high
availability.

A command counts as a reviewer's or a tester's own check only when Paranoia ran it: the agent asks
through a tool, the app starts it in the run's container and reads its exit code from outside. The
run log is written inside the agent's container, so an agent could forge it, and no gate reads it.
Paranoia does not judge what a command proves: one that always succeeds counts too, and its output
comes from inside the container. The command is on the card for the owner to read. Files an agent
attaches (screenshots, reports) are the agent's word
([who records what](docs/how-it-works.md#gates-and-evidence)).

## Why it is built this way

| Choice | The problem it solves | Considered instead |
|---|---|---|
| A fresh container per run, a workspace that stays | Isolation without forgetting | One long-running container; a new session every time; a git worktree |
| The card's position is a row in Postgres, moved by a small engine | Lost wake-ups, and a board that does not show the truth | DBOS, Temporal, Hatchet |
| Gates in the engine, evidence checked in the database | Agents that skip the reviewer | Rules in the prompt; a model as the judge |
| Go, in a few static binaries | One person installs, updates and trusts it all | Python with FastAPI |
| Pages from the server, with htmx | A GUI for every setting, without a second application | React with a build chain |
| Rootless Podman | Starting agents must not be a way to become root | Docker |
| A proxy with a list per run | A misled agent sending data anywhere | A password per run; reloading the proxy |
| OpenBao behind a separate broker | Agents that run as the user who holds the secrets | Infisical; environment files |
| Forgejo as the code host in the box, GitHub if you prefer | Protected branches and checks before agents may write code, without an outside account | GitLab; Gitea |
| Vendor harnesses, unchanged, behind a contract | Being tied to one vendor | Our own agent loop; OpenCode; LiteLLM |

The reasons, the trials behind them and what each choice costs are in
[`docs/design-decisions.md`](docs/design-decisions.md).

## Harnesses

A harness is the agent CLI that runs inside the container. Paranoia runs unmodified vendor
binaries behind a small contract, so a project's container can use any harness for which there
is glue.

- **Pi** is the default choice. It works with OpenAI-compatible providers such as OpenRouter.
- For Claude subscription models, use the **claude** harness.

Each agent picks its provider, model and harness on its Config page.

## Install

Paranoia targets one Linux host (Ubuntu with systemd), on x86-64. You build a release from a clone,
copy it to the host, receive it and install it:

```sh
git clone <this repository> paranoia && cd paranoia
ops/release-build.sh <out dir>        # on a Linux x86-64 build machine: no root; downloads the pinned Go, Pi and Claude CLI
# copy the four files it wrote to the host and receive them (docs/install.md, section 3), then as root:
bash /usr/local/lib/paranoia/<commit>/ops/install.sh --access local
```

The build needs a Linux x86-64 machine with about 3 GB of free disk; it can be the host itself.
[`docs/install.md`](docs/install.md) starts with every command from the clone to the first page.

An agent runs only on a harness that passed its contract tests. The repository ships the results of
our own runs (`harness/PROOFS.json`), and the build holds every harness to them, byte for byte. That
file is not signed: it is worth the trust you place in the repository you cloned.

The memory service is built in only when you give a checkout of it (`HMS_REPO=<checkout>`); without
it the Memory page cannot connect one.

The installer sets up Postgres, the vault, the egress proxy and the services (the memory service
only with `--memory yes`; it can be connected later from the GUI),
prints the vault's keys once, and ends with a one-time link where you set the owner's password.
Everything after that happens in the GUI.

### Reaching it

Paranoia is private by default: its services listen on the host itself, and nothing is served to
the internet.

- **With Tailscale** (`--access tailscale`), the GUI has an https address on your private network.
  Tailscale brings the certificate, so no web server is needed.
- **Without it** (`--access local`), you open the GUI through an SSH tunnel. Another VPN works too,
  if you set it up yourself.
- **A public address is not a supported install option.** Sign-in is a password only, so do not put
  the page on the internet by itself. If you need one, read
  [`docs/install.md`](docs/install.md), section 7, first.

More:

- [`docs/install.md`](docs/install.md): install, upgrade, rollback and restore.
- [`docs/integrations.md`](docs/integrations.md): model providers, code hosts, credentials, tool
  servers and skill sources.
- [`docs/how-it-works.md`](docs/how-it-works.md): what Paranoia does, mechanism by mechanism, and what it does
  not do.
- [`docs/design-decisions.md`](docs/design-decisions.md): what was chosen, what else was considered, and why.
- [`docs/architecture.md`](docs/architecture.md): the parts, where secrets stay, ways in and out, what
  happens when a card starts.
- [`docs/environment.md`](docs/environment.md): what a project's runs get.
- [`docs/testing.md`](docs/testing.md): how the product is tested.
- [`DEPENDENCIES.md`](DEPENDENCIES.md): every dependency, pinned, with its licence.

## Repository

The code is Go (`cmd/`, `pkg/`) with server-rendered pages (`web/`), SQL migrations, harness glue
(`harness/`), shipped connectors and seeds (`connectors/`, `seed/`), install and deploy scripts
(`ops/`) and the test machinery (`ci/`). It builds offline from `vendor/`. The binary, database
schema and Go module are named Agent Orchestrator (`ao`).

## Licence

Paranoia is licensed under the GNU Affero General Public License v3.0; see [`LICENSE`](LICENSE).
