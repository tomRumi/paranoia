# Dependencies

Policy: as few as possible, each pinned and its licence known. `ci/allowed-deps.txt` lists every vendored Go module (direct ones marked); `ci/deps.sh` fails on anything else. The build needs
no network (`-mod=vendor`, `GOPROXY=off`). Licences are checked by `ci/gates/licence-check.sh` (no AGPL or SSPL). Versions below are the ones in `vendor/modules.txt` and `ops/pins.txt`; those
files are the source of truth.

## Go modules (compiled)
| Module | Direct | Licence | Why |
|---|---|---|---|
| github.com/jackc/pgx/v5 (5.12.0) | yes | MIT | Postgres |
| github.com/jackc/pgpassfile, pgservicefile, puddle/v2 | no | MIT | pgx |
| golang.org/x/crypto (0.58.0) | yes | BSD-3 | argon2id passwords; ssh and ssh/knownhosts (the broker's SSH tool) |
| golang.org/x/oauth2 (0.35.0) | yes | BSD-3 | the broker's OAuth refresh-token sign-in; also brought by the MCP SDK |
| github.com/modelcontextprotocol/go-sdk (1.8.0) | yes | Apache-2.0 (some MIT) | MCP gateway, factory tools, the deputy-owner's tool server |
| github.com/yuin/goldmark (1.8.8) | yes | MIT | Markdown of cards, scopes and decisions as HTML (`pkg/richtext`) |
| google/jsonschema-go, segmentio/encoding and asm, yosida95/uritemplate | no | MIT, BSD-3 | the MCP SDK |
| golang.org/x/sync, x/sys, x/text, x/time | no | BSD-3 | pgx, crypto, the MCP SDK |

16 modules in all. Binaries: `ao`, `ao-broker`, `aclhelper`, `sockfwd`.

## Toolchain (pinned in `ops/pins.txt`, sha256 checked)
Go 1.26.12 tarball.

## Images by digest (`ops/pins.txt`)
quay.io/podman/stable (Apache-2.0; the builder of project images, pkg/imagebuild), postgres 18, alpine 3, debian stable-slim (agent environment base), python 3.12-slim (test fakes only),
ubuntu/squid (the egress proxy), node 24 trixie-slim (browser image base), Playwright (UI tests), golang (the off-box test run), gitleaks (MIT; the secret scan of a card's job takes the program out of it), jq 1.7.1 (MIT; the card's job takes the program out of its image). The shipped image recipes are in `images/`.

## Frontend, vendored, sha256 in `web/static/SHA256SUMS`, checked by `ci/gates/static-sha.sh`
htmx 4.0.1 (0BSD) with its SSE extension, SortableJS 1.15.7 (MIT), Bootstrap 5.3.9 (MIT; css and the bundle with Popper). Licence files: `web/static/LICENSE.*`. Playwright-core 1.64.1 for
the UI tests (npm tarball, sha512 pinned, unpacked by `ci/services.sh`, no `npm install`).

## Harness trees (downloaded by pin, mounted read-only at /opt/harness; self-update off)
| Harness | Version | Source and pin | Licence |
|---|---|---|---|
| Pi | 1.5.0 | GitHub release tarball, sha256 in `ops/pins.txt` | MIT |
| Claude CLI | 2.1.311 | npm `@anthropic-ai/claude-code-linux-x64`, sha512 in `ops/pins.txt`, native binary unmodified, not redistributed in this repository | Anthropic's own terms (LICENSE.md inside the package) |

`ops/harness-stage.sh` stages each tree from its pin with the glue (`harness/<name>/run`), `sockfwd` and a `manifest.json` carrying the tree hash; a release proves each tree against
the harness contract (`docs/install.md`).

## Host services (installed by `ops/install.sh`, pinned in `ops/pins.txt`)
PostgreSQL 18 (Ubuntu package), rootless podman, OpenBao 2.7.4, ntfy, the memory service hms (built from its own repository at `HMS_COMMIT`), and optionally Forgejo with its runner,
Tailscale and Ollama (an embedding model for the memory service).
