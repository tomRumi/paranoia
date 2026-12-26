# Design decisions

What was chosen, which problem it solves, what else was considered, and what it costs. Most choices were made in November 2026, after trials on a real host; the figures are from those trials and are not benchmarks. A decision is open to change when its reason no longer holds.

## What everything is measured against

Paranoia came out of running agent teams with existing tools: Paperclip, Multica, Hermes and OpenProject with a runner of our own. The agents did useful work in all of them. What failed was around the agents: gates that were only instructions, wake-ups that got lost, state that lived in logs, and glue that broke on upgrades. So a choice had to answer:

1. Does the system hold the rule, or does it ask the agent to?
2. Can one person run it on one host, and understand what broke?
3. How much does it bring along that must be patched?

## Why a product of its own

- **Chosen:** one application that holds the board, the workflow, the agents and the runs.
- **Considered:** staying with one of the four tools above, or taking a general workflow tool (n8n, Windmill) as a whole.
- **Why not:** each tool lacked one of the parts, and the missing part became glue. We listed 13 failures a production system must survive, such as a killed container, a restart with runs in flight, or a duplicate event. A workflow engine helped with about 7 of them; the rest was our own code in every option.
- **Cost:** everything here is ours to maintain.

## Work and state

### A fresh container per run, and a workspace that stays

- **Problem:** a container that lives on collects leftovers and is hard to trust. An agent that starts from nothing each time has to find everything out again.
- **Chosen:** the container is made for one run and thrown away. The agent's workspace, which is its files and its harness session, is kept per card and per agent until the card is Done.
- **Considered:** one long-running container per agent; a new container with a new session every time; a git worktree per task under one account.
- **Why:** isolation and memory are separate needs. A send-back, an answer or a re-run continues the same conversation, inside a new wall. A git worktree separates files, not access.
- **Cost:** disk space until the card is Done. A long session is still sent to the model again, and the harness shortens it when it gets too long.

### The card's position is a row in Postgres

- **Problem:** lost wake-ups, and a board that shows something else than what is happening.
- **Chosen:** a small engine that looks at the cards, makes one step in one transaction, and looks again every few seconds. The board reads the same row.
- **Considered:** DBOS (chosen first, then dropped), Temporal, Hatchet.
- **Why:** the durable-workflow tools replay code, so a running card would be tied to a version of the program. In our trial our own engine passed the same failure tests with less to run beside it.
- **Cost:** the first version had four real defects that only hostile tests found. Those tests are therefore part of the product (`docs/testing.md`).

### Gates in the engine, evidence in the database

- **Problem:** agents that move their own cards and skip the reviewer.
- **Chosen:** no agent at work on a card has a tool that moves it. The deputy-owner can move and re-run cards where the owner ticked it on the workflow (Who may move what), never past a gate that is not passed. The engine checks recorded evidence with a query before anybody decides.
- **Considered:** rules in the prompt; a model that judges whether the evidence is good enough.
- **Why:** a rule in a prompt holds until the agent forgets it, and a model as a judge can be talked round.
- **Cost:** the check sees that evidence exists and where it comes from, not whether it is good. That stays with the reviewer and the owner.

### Paranoia runs the check itself

- **Problem:** the proof that a reviewer had looked was read from the run log, which the run's own container writes: two lines added by hand passed a gate.
- **Chosen:** a factory tool, `run_check`. The app runs the named command in the run's container and keeps the exit code.
- **Considered:** a separate user for the harness (the vendor's tool starts the agent's shell as its own user); a fresh container per check (costs a start and a copy each time); reading the log more strictly (still the agent's file).
- **Why:** an exit code read outside the container cannot be written from inside it.
- **Cost:** a check is one more tool call. It shows that a command ran and how it ended, not that the command was a good one.

## Technology

### Go

- **Problem:** one person has to install, update and trust the whole thing on one host.
- **Chosen:** Go, built offline into a few static binaries, with 15 modules in all.
- **Considered:** Python with FastAPI, where most of the earlier runner could have been kept in part.
- **Why:** nothing to install on the host beside the binaries, few dependencies to watch, small memory use, and a language made for many things waiting at the same time. The Python stack brought 36 packages and a runtime.
- **Cost:** the earlier Python runner was written again.

### Server-made pages with htmx

- **Problem:** a GUI for every setting, without a second application to maintain.
- **Chosen:** HTML from the Go server, htmx, SortableJS and our own workflow canvas. The files are in the repository; there is no npm at build or run time.
- **Considered:** React with React Flow and Vite (about 90 packages); the Drawflow canvas (no longer maintained).
- **Cost:** the designer is plainer than one made with React Flow.

### Postgres

- **Chosen:** one database for all state, from the distribution's package, reached over a Unix socket.
- **Why:** the engine needs transactions, row locks and notifications, and the owner needs one thing to back up.

### Rootless Podman

- **Problem:** the program that starts agents must not be a way to become root.
- **Chosen:** rootless Podman, each run on an internal network of its own.
- **Considered:** Docker.
- **Why:** the Docker daemon runs as root, and an account that may use it is as good as root. Every wall we tested held with rootless Podman.
- **Cost:** about 0.1 second more per start. It is container isolation, not a virtual machine: a kernel flaw is outside what it protects against.

### An egress proxy with a list per run

- **Problem:** an agent that is misled can send data anywhere.
- **Chosen:** Squid, with a small helper that finds the run by its network and checks that run's own list. A global never list comes first.
- **Considered:** a proxy password per run; loading the proxy's configuration again for each run, which dropped requests in our trial.
- **Cost:** a host that is missing from the list has to be added by the owner.

### A vault and a separate broker

- **Problem:** agents ran as the user that held the secrets.
- **Chosen:** OpenBao, read by one process, the broker, which runs as a user of its own and adds the credentials to calls outside the container.
- **Considered:** Infisical (reading its audit log needs a paid licence when self-hosted, and it brings more services); keys in environment files.
- **Why:** rights per role and a log of every read, under an open-source licence.
- **Cost:** a vault has to be unsealed and backed up. A Claude subscription token is the exception: it does enter the container.

### Vendor harnesses, unchanged

- **Problem:** being tied to one vendor's agent program.
- **Chosen:** the vendor's own program behind a small contract that each must pass. Pi and Claude CLI today.
- **Considered:** our own agent loop, OpenCode, Hermes, and LiteLLM as a common model layer.
- **Why:** our own loop had no prompt caching and no way to shorten a long session, so it cost two to four times as much. OpenCode passed and is a sound alternative; Pi was lighter. LiteLLM brought 58 packages and frequent security fixes.
- **Cost:** each new harness needs its glue and its proof.

### A code host in the box

- **Problem:** protected branches, checks and merges are needed before agents may write code, also on a host without outside accounts.
- **Chosen:** Forgejo comes with the installer and can be left out. GitHub works as well.
- **Considered:** GitLab, which is far heavier than one host needs; Gitea, which Forgejo comes from and which would have worked too.
- **Why:** one Go program, small enough to run beside everything else, with protected branches and checks built in, and run by a non-profit.

### Memory as a separate product

- **Problem:** what agents learn should not be locked into this program.
- **Chosen:** harness-memory, optional, reached over MCP. It keeps Markdown files in git, which a person can read and correct.
- **Cost:** one more service to run, if you want it.

## Deliberately left out

- **Caps on turns, tokens and spending.** A cap stops good work and bad work alike. A run ends when it makes no progress or gets too old.
- **More than one host.** High availability would add the parts that one person cannot look after.
- **A public address.** The page is reached over a private network or an SSH tunnel.
