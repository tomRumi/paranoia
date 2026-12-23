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
- security: true agent isolation, agents cannot fake tests, have real isolation environment.
- productivity: paranoia self-learns through the concept of the Depury Owner agent, which sits outside of projects and has the responsibility and
  the tools to monitor and manage Paranoia as an always on, active DevOps engineer.

Paranoia tries to balance productivity and security.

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
internal network, with a read-only root file system and no added privileges. The agent's
workspace (its files and its harness session) is kept per card and per agent, so a retry or a
send-back continues where that agent stopped. The container itself is thrown away after each
run.

Why this shape:

- **Isolation.** One confused or steered run cannot reach another run, the host, or a system it
  was not given. Its only ways out are a socket to Paranoia's broker and an egress proxy that
  checks the run's own allow-list. A global never list (for example, your production site) is
  checked before any allow.
- **A clean slate per wake.** Nothing from an earlier run lingers except the agent's own workspace
  for that card.
- **Attribution.** Each run is one agent on one card, so its tool calls, network requests, results
  and evidence belong to that run and are shown on its page.
- **No shared state between agents or cards.** Agents do not share a workspace. Work passes
  between them through git and through the card itself.

## How a card moves

The owner places a card on the board. From then on the **engine** moves it: it wakes the agent of
each step, waits for the run to end, checks the gate, and moves the card forward or back.

- An agent ends its run with a typed result through a tool. It has no tool that moves a card.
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
container, or prompt injections a classifier does not recognise. The run log, including which
commands a reviewer ran, is written inside the agent's own container, so an agent that sets out to
forge its log could. Gate decisions, tool-server calls and network requests are recorded outside
it, by the app, the broker and the proxy. It runs on one host with no high availability.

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
