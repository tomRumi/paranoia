# OpenBao layout (agent_orchestrator, 2026-11-04)

Three new KV v2 mounts. The old mount `factory` stays untouched (copy, don't move); spikes and old tools read it. Names are for humans.

| Mount / path | Fields | For | Who may read |
|---|---|---|---|
| `agent_orchestrator/providers/openrouter` | `api_key` | model provider key | broker AppRole `ao-broker` |
| `agent_orchestrator/providers/anthropic` | `oauth_token` | the shared Claude (Max) token, once; also `api_key` if an API key is ever bought | `ao-broker` |
| `agent_orchestrator/providers/<name>` | per provider | `nous`, others later | `ao-broker` |
| `agent_orchestrator/codehosts/<name>` | `token` | a code host's bot token (design v3 M3 §5.2: class tool, connector only, shared), declared on Resources → Code hosts or by `ao codehost register` (the bundled Forgejo's, written by `ops/forgejo/bot.sh` with the admin login); the broker hands it to the host's module only | `ao-broker` (read), `ao-secret-writer` (write; delete on the host's Remove) |
| `agent_orchestrator/credentials/<name>` | `value`, or the fields the owner named (up to 8) | a shared credential declared on Resources → Credentials (class tool or secret file, ao.secret_refs.kind); a project's own is `projects/<slug>/<name>` | `ao-broker` (read), `ao-secret-writer` (write; delete on Remove) |
| `agent_orchestrator/memory/<namespace>` | `admin` in every namespace; `run.<agent>` per agent of a project, `agent`, `read` (by kind of namespace: pkg/memory TokensOf) | the hms tokens of a namespace of this product (`ao-shared`, `ao-a-<agent>`, `ao-p-<slug>`); made by the broker (pkg/memory), only digests go to hms's token directory | `ao-broker` (read), `ao-secret-writer` (write) |
| `agent_orchestrator/agents/<agent>/...` | | other per-agent machine secrets | `ao-broker` |
| `agent_orchestrator/services/<name>/...` | | `ntfy` (publish token), `forgejo-webhook` (field `secret`: the code host's webhook secret, pkg/broker webhook.go; made random by the broker, with the writer, when a project's pick first makes a repository's webhook: pkg/broker codehost.go), `postgres`, `db`, `ci/tester-login` (login and password of the CI test user) | `ao-broker` |
| `projects/<slug>/expected-keys` | `keys` | the project's listing of the keys it is expected to hold (names, never values); made when the project is created (pkg/provision) | `ao-broker` |
| `projects/<slug>/site-mcp` | as the owner stored it: connection fields of the site's MCP client (field names are listed in the owner's project, owner-config `projects/<slug>/proof.env`) | the site's MCP connection | `ao-broker` |
| `projects/<slug>/browser-admin` | `username`, `password` | the login agents use in a browser (task rule, audited) | `ao-broker` |
| `projects/<slug>/ssh` | `private_key`, `known_hosts` | ssh access for the connector only | `ao-broker`, **never handed to an agent** |
| `owner/session/<name>` | as the owner stored it (`ops/openbao/owner-session.sh put <name> <field>`) | the owner's working credentials for their interactive session on the box (site app passwords, API keys, SSH keys, tokens); the owner's decision 2026-11-18, Mac exit | the owner's UI user, and AppRole `owner-session` (create, read, update, delete, list on this folder only) |
| `owner/...` | any | the owner's own logins and keys shared between people | **only the owner's UI user** (policy `ao-owner-ui`); no machine role |

What does not go in: human browser logins. The app stores a password hash only; the owner's own login lives in their Mac Keychain (`ops/owner-login.sh`).

**Flat by rule.** `projects/<slug>/<name>`, no subfolders such as `site/` or `launcher/`. Which workflow step or agent gets which secret is configuration in the app (`env_versions.secrets`, `mcp_servers`, `projects.connector_config`), not part of the path.
**Connector-only credentials** (for example `ssh`) are marked in the app as never given to agents. The broker enforces it: a tool grant naming such a secret is refused at Save and again when a run is prepared. Marker and test land with the broker's secret handling (backlog M2.2); the mount layout is ready for it.

Roles and policies, per mount (files in this directory, written by `layout.sh`):
- AppRole `ao-broker`: policies `ao-read`, `projects-read` (read values, bound to 127.0.0.1). Files `/srv/ao_broker/approle/broker-{role,secret}-id`, owner `ao_broker`, mode 0600.
- AppRole `ao-secret-writer`: policies `ao-write`, `projects-write` (create/update, names and versions, never read a value back; delete only on a project's entries, a project's memory entry, and `agent_orchestrator/{credentials,codehosts,providers}/*` for the Credentials page's Remove). Files `.../writer-*`.
- AppRole `owner-session`: policy `owner-session` (`owner/data/session/*`, `owner/metadata/session/*`; no other path, no `sys/`, no `auth/`), no default policy either (so not even `auth/token/`), bound to 127.0.0.1, token 10m/30m. It is the owner's own session, not a machine role: no service or agent holds it. Its credential is a systemd user credential of the session's user, `~/.config/paranoia/owner-session.cred` (role_id and secret_id, encrypted for that user on this host), made by root with `ops/openbao/owner-session.sh deliver <user>`; the same script, as that user, does `get`, `put`, `list`, `rm`. `ci/box/M0.4.sh` proves it can use `owner/session/` and is refused on the rest of `owner/`, the other mounts, `sys/` and `auth/`.
- Userpass `owner`: policies `owner-ui` (`path "*"`, every capability including sudo: full admin, the owner's decision, 2026-11-04) and `ao-owner-ui` (the three new mounts, named; redundant while `owner-ui` is on). `ci/box/M0.4.sh` asserts the decision from the data and exercises the powers only on objects it creates under a random `m04-probe-*` name, then proves every real entry, policy, user and mount unchanged by fingerprint.
- No policy of any machine role names `owner/` (`owner-session` names only `owner/session/`, and is the owner's, above). `ci/box/M0.4.sh` proves refusal for `ao-broker`, `ao-secret-writer` and the old `launcher` role, and then for every other AppRole the server lists and every userpass user except `owner` (by the policies each carries, so a role added later is checked too).
- **Break-glass exception, on purpose:** AppRole `admin` (policy `factory-admin`, path `*`) reads `owner/` like everything else. It is root's own login (`/root/openbao/admin-*-id`, root-only files), used to change policies and mounts; it is not a machine role and no service or agent holds it. The test asserts both facts (it can, and `ao_app`, `ao_broker`, `ao_ci` cannot read its files), so a change to either is noticed.

How policy rights are obtained: AppRole `admin` (policy `factory-admin`, path `*`, bound to 127.0.0.1) through sudo, files `/root/openbao/admin-{role,secret}-id` (`factory/openbao/bootstrap.sh:21-28`). `layout.sh` and `ci/box/M0.4.sh` log in that way and list `bao policy list` and `bao audit list`.

Copied from the old mount (values never printed): openrouter key, Claude token, the tester memory tokens.
