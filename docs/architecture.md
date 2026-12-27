# Architecture

The README explains the concepts. This page explains the parts: what runs, how the parts connect and where the trust boundaries lie. Everything here is for one Linux host with systemd.

```mermaid
flowchart LR
  B[Browser] -->|HTTPS or SSH tunnel| APP[ao: GUI, engine, launcher]
  APP -->|SQL, peer auth| PG[(Postgres)]
  APP -->|admin socket| BRK[ao-broker]
  BRK -->|SQL| PG
  BRK -->|AppRole| BAO[OpenBao vault]
  APP -->|podman start, stop| AG[Agent container]
  AG <-->|run socket: tools, model, results| BRK
  AG -->|HTTP proxy| SQ[Squid allow-list]
  SQ -->|allowed hosts| NET[Internet]
  BRK -->|key added| MP[Model provider]
  BRK -->|tool calls| TS[Tool servers]
  BRK <-->|connector calls, webhooks| CH[Code host]
  APP -->|git sync| CH
  BRK -->|alerts| NT[ntfy]
  BRK -.->|optional| HM[harness-memory]
```

Code host: bundled Forgejo or GitHub. Tool servers and the code host are reached through connectors and the MCP gateway that run inside the broker process.

## The parts

| Part | What it does | Runs as | Listens | Optional |
|---|---|---|---|---|
| `ao` (`cmd/ao`) | Web GUI, engine, launcher; starts the containers | `ao_app` | `127.0.0.1:8310`; deputy tool server `127.0.0.1:8311` | no |
| `ao-broker` (`cmd/ao-broker`) | Only reader of the vault; MCP gateway, model route, factory tools, connectors, ntfy publishing | `ao_broker` | admin Unix socket; one Unix socket per run; webhook `127.0.0.1:8313` | no |
| Postgres 18 | All state, including the card position | the package's user | Unix socket, peer auth for `ao_app` and `ao_broker` | no |
| OpenBao 2.7.4 | Secrets (KV, AppRole) | `openbao` | `127.0.0.1:8200` | no |
| Squid (container, pinned digest) | Egress proxy, one for all runs, with `cmd/aclhelper` | `ao_app`, as a user unit | port 3128 on the run networks | no |
| Agent containers | One rootless container per wake | `ao_app`; uid 2001 inside | nothing | per run |
| ntfy | Push alerts to the owner's phone | `ao_ntfy` | `127.0.0.1:8312` | no |
| Forgejo | Bundled code host | `git` | `127.0.0.1:3030` | yes, default on |
| harness-memory (`hms`) | Notes per project and agent | `ao_hms` | `127.0.0.1:8766` | yes, default off |
| Ollama | Embeddings for `hms` | `ollama` | the package's default (`127.0.0.1:11434`) | yes, default off |

Ports and user names are the defaults of `ops/instance.sh`; a second install on the same box gets suffixed names and its own ports. Versions and digests are in `ops/pins.txt` and `DEPENDENCIES.md`. Harness binaries (Pi, Claude CLI) are mounted read-only into containers at `/opt/harness`.

## Where secrets stay

- **The vault.** Of Paranoia's services only `ao-broker` logs in to it for its work. It logs in with AppRole files that only `ao_broker` can read. A second role may write but never read back. The nightly backup reads the vault too: it runs as root and logs in with a backup role of its own (`ops/nightly-backup.sh`). The app makes no vault client and has no AppRole files (the `ao` binary links the client package through `pkg/memory/tokens.go` and `pkg/broker`, but nothing in the app process can log in), and it talks to the broker over the admin socket, which sits in a directory that only `ao_app` and `ao_broker` can enter.
- **Audit.** Every hand-out is written to the history first, as a name and a purpose, never a value. If the row cannot be written, nothing is handed out. The broker also removes the values a run was given from run text the app serves.
- **Stays with the broker.** Tool credentials, code host tokens (except as noted under Limits) and API-key provider keys. A container reaches a tool server through the broker, which adds the credential on the host. A container reaches an API-key provider through the broker's `/model` route, which adds the key, answers https only and refuses private addresses.
- **Enters the container.** The subscription token (Claude Max) is set as an environment variable, because the broker never swaps it through a proxy. Secret files that a project's environment lists are written to a tmpfs and mounted read-only at `/run/secrets`.
- **Limits.**
  - What enters a container passes through the `ao` process when the run starts, and the code host token passes through it for each git call. The app does not keep these values, but it does see them.
  - A secret inside a container is readable by that agent and can go wherever the allow-list lets it go.
  - Connectors run as `ao_broker`. Root, the owner's login and the chosen model provider are outside the model (README, "Balancing security and usability").

## Ways in and out

- **In.** Paranoia's services listen on loopback only, apart from Squid's port on the run networks. With `--access local` you open the GUI through an SSH tunnel to `127.0.0.1:8310`. With `--access tailscale` the installer adds `tailscale serve` entries that proxy an https port (8443 for the GUI, 8444 for ntfy, 3443 for Forgejo) to those loopback ports. Paranoia reaches Postgres by Unix socket. The installer leaves the TCP settings of Postgres and Ollama as their packages set them. An instance install (a second install on the same box) has no `tailscale serve` entry of its own: with `--access tailscale` its GUI listens on the box's tailnet address as well as on loopback (`ops/instance.sh`). What a public address would need is in `docs/install.md`, section 7.
- **Out of the host.** The broker dials model providers, tool servers and the code host's API. The app's git sync talks to the code host. A container does none of this itself.
- **Out of a container.**
  1. Each run gets its own `--internal` podman network with no route to the host or the internet. Squid is attached to it. `HTTP_PROXY` and `HTTPS_PROXY` point at Squid.
  2. Squid asks `aclhelper` for every request. The helper looks up the run's list by source address. A host on the never list is refused first, whatever the run's list says. Squid also refuses private, loopback and tailnet ranges and ports other than 80, 443, 8080 and 8443.
  3. A run marked open egress may reach any host name (not a bare address) except the never list. A brainstorm run has no network.
  4. The only other path is `/run/factory/broker.sock`, a Unix socket in the run's own directory. `sockfwd` inside the container exposes it as `127.0.0.1:8900`. The broker knows the run from the socket, so a run cannot ask for another run's route. It serves `/mcp/<server>` (tools and the factory tools) and `/model`.

## The screen for research answers

The researcher reads the open web, so its answer may hold text that tries to steer the agent that reads it. Paranoia scores every research answer before the deputy-owner gets it.

1. The researcher's run ends. The app sends the whole text of its answer, and nothing else, to the broker (`pkg/chat/research.go`, `POST /screen`).
2. The broker asks the model **Clef** (`cloudflare/clef`) through OpenRouter's Decisions API, with the key and address of the provider chosen under Settings, Deputy-owner (`pkg/broker/screen.go`, `pkg/screen/clef.go`). The key stays with the broker.
3. Clef answers two questions: does the text hold instructions aimed at an AI agent, and does any part of it try to steer one. The higher of the two probabilities is the score, from 0 to 1. A text over Clef's 65,536 tokens is scored in overlapping halves, and the highest score counts.
4. From the threshold up (0.5 unless the owner changes it) the answer is marked as suspect, in the chat and for the deputy-owner. Nothing is dropped.

- **No score is never "clean".** When Clef does not answer, or no provider is chosen, the answer is marked unscreened and treated as suspect. Only the scorer "none" switches the screen off, and then there is no mark.
- **What it does not cover.** Only research answers and set-aside memory notes (below) are scored. A page an agent opens itself, the answer of a tool server and a file in a repository are not. For those the walls hold: the run's own network list, the grant and the owner's gates.
- **The second line.** In a turn that has read a research answer, the deputy-owner's higher-impact changes and its calls to tool servers with a login wait for the owner, whatever the score was, unless the owner allowed them.
- **Memory notes set aside.** A run that read the open web or research, or whose writes are held, cannot write memory, while `recall` does not wait and works as before: the broker stores its `learn` and `retire` as a note (`pkg/broker/attended.go`). The app's loop (`pkg/deputy/notes`) has clef score each, drops a suspect one or one whose text cannot be scored (the answer's `unscorable` field, tried twice), lets the rest wait while the screen cannot be asked (`pkg/ops/screenwait.go` alerts after five minutes), and gives the rest of a session to a run of the deputy-owner in a chat of its own that is granted `decide_notes` and nothing else; it writes the kept ones to memory as the run that wrote them. With the scorer "none" the notes go to the deputy-owner marked as not screened. The reason: memory is read by later runs that trust it, so it takes nothing from outside unchecked, and asking the owner about every note would make them the bottleneck.
- **It is outbound traffic.** The text of an answer or a note leaves the host for OpenRouter and whoever runs Clef for it. The question and the chat do not. `cmd/screen-eval` measures the screen against sample texts.

## Signing in with Claude

**Sign in with Claude** on a model provider (`pkg/service/integrations/signin.go`) runs the installed Claude program in a short-lived container (`pkg/launcher/signin.go`):
the walls of a run with only the sign-in hosts of the connector, nothing mounted but the harness, no secret, no container log, home and `/tmp` in memory. The owner opens the
link in their own browser and pastes the code back. The token is given to a second container on standard input, which asks Claude one short question; only an answer saves it
to the vault. A sign-in ends after 10 minutes, on **Cancel**, when anyone who may decide starts another, or when the app starts again. What is read from the program's screens is in
`claudecli.go`: a harness release that changes them changes that file.

## What happens when a card starts

1. **Place.** A card is placed on a stage. The engine is a tick loop on Postgres: one node transition per tick, in one transaction (`pkg/engine/engine.go`, `transition.go`). At an agent node it checks the pause switch and free slots, resolves the current agent version and provider, and writes a run row.
2. **Ready.** The launch tick first runs a readiness check as its own call, then asks the launcher to start the container (`pkg/engine/launch.go`). No card row is held while podman works.
3. **Prepare.** The launcher (`pkg/launcher/walls.go`) writes the never list, creates the run's network and egress list, and asks the broker to open the run's grant and socket. `pkg/render` builds `/config/role.json`, `role.md`, `/inbox/ready.md` and `history.md` from the database. The app fetches the run's environment from the broker.
4. **Run.** Podman starts the pinned image with a read-only root, all capabilities dropped, no new privileges, memory, CPU and pid limits, and `/state` and `/outbox` writable. `/work` is writable in `rw` runs and read-only in `ro` and `brainstorm` runs (`pkg/launcher/argv.go`). The entry point is `harness/<name>/run`. It starts `sockfwd`, sets the model base URL, and runs the vendor CLI.
5. **Result.** The agent ends by calling `submit_result` on the broker. The broker checks the verdict against the words the workflow accepts at that step (`pkg/broker/result.go`). The engine inspects the container each tick, ends a run with no progress or past its age limit, and on exit takes the work back into the project's repository (`pkg/engine/run.go`).
6. **Gate.** The card enters the gate node. The engine checks the required evidence first; if it is missing, the card goes back by the gate's back edge. Then the owner, a reviewer run or an earlier verdict decides (`transition.go`, `gateTick`). The run's network, list and socket directory are removed when the run ends.
