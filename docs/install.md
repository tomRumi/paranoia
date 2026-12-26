# Installing Paranoia

How a machine gets Paranoia, and how it is upgraded and rolled back. Written from `ops/install.sh`, `ops/box.sh`, `ops/release-build.sh`, `ops/release-recv.sh` and `ops/deploy.sh`.
When one of them changes, change this page with it.

## Quick start
The host is a fresh **Ubuntu 26.04** server on x86-64 that you reach over ssh with `sudo`. We test on 4 GB of memory, 2 CPUs and 40 GB of disk. The build can run on the host itself, or on
any other Linux x86-64 machine.

1. **Build** (as your own user, not root):
   ```
   sudo apt-get update && sudo apt-get install -y git curl jq openssl
   git clone <the repository> paranoia && cd paranoia
   ops/release-build.sh ../release        # a new or empty directory for each release
   ```
2. **Copy** the four files to the host, when you built elsewhere: `scp -r ../release <user>@<host>:`, then `ssh <user>@<host>`. On the host itself: `cd ..`.
3. **Receive and install.** The commit is the long id in the file names; the first line reads it from there:
   ```
   cd release && C=$(basename paranoia-*.tar .tar | cut -d- -f2)
   sha256sum -c paranoia-$C.SHA256SUMS && cat paranoia-$C.meta release-recv.sh paranoia-$C.tar | sudo bash -s
   sudo bash /usr/local/lib/paranoia/$C/ops/install.sh --access local
   ```
4. **Keep the vault's keys.** The install takes a few minutes and shows them once. Store both off the host.
5. **Open the page.** On your own computer: `ssh -N -L 8310:127.0.0.1:8310 <user>@<host>`, then open the address on the install's last line (`RESULT access_url=`). There you set the owner's
   password, and a list on the first page says what to do next.

Two options you may want, both explained by `ops/install.sh`'s own header:
- `--access tailscale --tailscale-authkey <file> --box` instead of `--access local`: an https address on your Tailscale network, and no tunnel.
- `--never-hosts <file>`: hosts that no agent may ever reach, whatever a project allows, such as your live website. A text file with one host per line; `#` starts a comment, and a
  leading dot (`.example.org`) means the host and every name below it. Without it the list starts empty. You can add hosts later on Settings → Limits, Never list.

## 1. Two profiles, one installer
`ops/install.sh` installs production (the install named `app`) in one of two profiles, recorded once as `AO_PROFILE` in `/etc/ao_app/instance.env`:

| | product (default on a fresh machine) | devbox (the box that builds Paranoia) |
|---|---|---|
| Postgres, OpenBao, squid, ntfy, the units, `--access local\|tailscale` | yes | yes |
| the memory service harness-memory (hms) | only with `--memory yes`, or later from the Memory page (Connect harness-memory) | the same |
| binaries | prebuilt, from the release (`bin/SHA256SUMS`) | built on the box from source (`ops/build.sh`) or prebuilt |
| Go toolchain | no | root's Go at the pin (`/usr/local/lib/paranoia/go`) |
| CI user `ao_ci` and its tmpfs | no | yes (its public key is the argument) |
| Forgejo runner, CI squid, rootless podman for `ci` | no | yes |
| Forgejo (bundled, optional) | yes; `--forgejo no` skips it | yes |
| Ollama and its embed model | only with `--ollama yes` (hms answers by keyword without it) | yes; `--ollama no` skips it |

The memory service is a product of its own, and Paranoia works without it: runs then get no memory mounts. To attach it later, the owner presses **Connect harness-memory** on
the Memory page (or allows the deputy-owner's integrations, which can do the same). The box installs hms from the running release and deploys that release again with memory on
(`ops/memory/attach.sh`; by hand, as root, the same script of the running release).

The dev-box layer is a layer: `--profile devbox <key>` on a product install adds it. The other way is refused, because no script removes that layer. A box with `ao_ci`, or a
production install from before the profile existed (it has an `app.env`), counts as devbox, so the box that builds Paranoia keeps its behaviour. An instance (`--instance <name>`)
has no profile of its own; it shares its box's parts.

**Test modules.** `--test-modules` is for a test install only (the CI acceptance VM; production never passes it). It records `AO_TEST_MODULES=yes`, and each deploy then
installs the product's test modules with the connectors (`ops/install-connectors.sh --with-test-modules`): `seed/connectors/fake` (a site connector) and
`seed/connectors/fake-provider` (a model provider with no key, for the fake harness). Both say `"test": true` in their manifest, and pages mark them. The install also starts the
test tool server `ao-testmcp.service` (`ci/fake/testmcp.py` on `127.0.0.1:8314`, bearer `testtoken`, a public test value) and prints `RESULT test_tool_server=` once it answers;
the acceptance adds it as a tool server and answers a project's slot with it (`ci/acceptance/README.md`).

**Model provider modules.** A model provider is a connector with profile `provider` (`pkg/connector`). Paranoia's `connectors/claude` and `connectors/openrouter` are
installed at every deploy like the code hosts; the owner's own (a folder in `CONNECTORS_DIR`) is installed the same way, root-owned. A module speaks the `anthropic` or `openai`
wire, offers the sign-in options its manifest declares, and names a **public https** address. A model on a private address (Ollama on the box or the LAN) is
refused: the egress proxy refuses private destinations for every run, and the only way in is the operator's own, box-wide `/etc/squid/private-ok.conf` (`acl private_ok dst <range>` lines, `ops/squid/squid.conf`; root edits it; it opens
the range to every run on the box, not to one provider).

**Adding a provider** is the owner's, on Resources → Models: pick an installed module and one of its sign-in options, paste the key or token. An API key or bearer token stays with
the broker: the run's harness calls the broker's model route, which adds the key per request. A run whose key is not held by the broker reaches its own provider's hosts
(the module's `egress_hosts` and its base URL's host) without the project's environment listing them; each is held to the never list, so a module whose host is on it is
refused at Add, and a never list changed later is a readiness finding that names the provider.

Every choice (`AO_ACCESS`, `AO_PROFILE`, `AO_OLLAMA`, `AO_FORGEJO`, `AO_TEST_MODULES`) is recorded; a rerun without the option keeps it. A recorded choice that changes (the dev-box layer added,
`--ollama yes` later) runs the box step (`ops/box.sh`) instead of only checking it. A part that is there and not chosen is left as it is, never removed. A dev box takes the CI
user's key on every run (as before the profiles).

## 2. The release
A release is four files made by `ops/release-build.sh`: it needs no root, and changes nothing outside `<out dir>` and its build home (`BUILD_HOME`, default `~/.cache/paranoia-build`).

**From a clone of the published repository** (the newcomer's path):

```
git clone <the repository> paranoia && cd paranoia
ops/release-build.sh <out dir>
```

Then copy the four files it names (below) to the host, receive them (section 3) and install. The clone has one commit and `origin/main`, and the build takes that commit as main (`KIND=main`, which
production takes, `ops/main-only.sh`). The published source carries the results of our CI's contract tests of the harness trees in `harness/PROOFS.json` (below), so no flag is needed: the build
checks every tree it stages against that file and fails, saying which tree, when a single byte differs. A commit without the file is refused, naming the three ways to go on.
**What that file is worth:** it is not signed. The check shows that a harness is the one the file names, not who wrote the file: whoever changes a harness in a fork can change the file as
well. Trust it as far as you trust the repository you cloned, or run the contract tests
yourself (`--prove`, below; that takes a box set up as ours, with the CI user and its stack).

The build machine needs (read from `ops/build.sh` and `ops/harness-stage.sh`):
- **Linux on x86-64.** The pinned downloads are the `linux-amd64` Go, the `linux-x64` Pi and the `linux-x64` Claude CLI. Other architectures are not built.
- **Tools:** bash, git (with the history of the clone), curl, tar, gzip, sha256sum, openssl, jq, and GNU coreutils and findutils (`find`, `xargs`, `install`). No C compiler: the build is static Go.
- **Network** to `go.dev` (the Go of `ops/pins.txt`, checked against its sha256), `github.com` (Pi) and `registry.npmjs.org` (the Claude CLI); each download is checked against the hash in `ops/pins.txt`.
  The memory service's modules come from the Go proxy, only when it is built (below).
- **Disk:** about 3 GB free. Measured: the caches in `BUILD_HOME` are about 1.1 GB (Go 0.27, modules 0.37, build cache 0.31, harness downloads 0.18), the tree being built about 0.5 GB, the tarball about 0.25 GB.
  The caches are kept for the next build; the tree is removed when the build ends.

The **memory service** (hms) is a product of its own. It is built into the release only when a checkout of it is given (`HMS_REPO=<harness-memory-service checkout>`, which must hold the commit `HMS_COMMIT` of
`ops/pins.txt`) or sits at `../harness-memory-service`. With none, the release is built without it and says so: Paranoia works, and its Memory page cannot connect harness-memory
(`ops/memory/attach.sh` refuses, "this release has no hms binary").

**On our own CI** (the box that builds Paranoia), the proofs are made, not shipped. From a commit of this repository and the memory service's checkout:

```
HMS_REPO=<harness-memory-service checkout> ops/release-build.sh --prove <out dir> [commit]
```

Which proofs a build uses is chosen by one flag, or by none:
- `--prove[=name,...]`: the contract suites run as the CI user (below); for a machine somebody will run agents on, as the box's own deploy does (`ops/autodeploy.sh`).
- none of the three: the commit's own `harness/PROOFS.json` (published copies of the source), every tree held to it. Without that file the build is refused (exit 2, naming the three).
- `--unproven`: builds on purpose without proof; its harnesses install unproven, so that no agent can run until a release with proof is installed.
- `--source`: the older source-only release that the target builds itself.

It builds `ao`, `ao-broker`, `aclhelper`, `sockfwd` and `hms` with the Go of `ops/pins.txt`, lists them in `bin/SHA256SUMS`,
and writes four files: `paranoia-<commit>.tar` (gzip), `.meta`, `release-recv.sh` and `paranoia-<commit>.SHA256SUMS`. The commit is the tip of `MAIN_REF` unless one is given. `MAIN_REF` defaults to
`refs/remotes/forgejo/main` (Forgejo's protected main, where Paranoia is built), else `refs/remotes/origin/main` (a plain clone); with neither the build stops and says to set `MAIN_REF`. KIND is `main` only for a
commit on that ref's first-parent line; production takes only `KIND=main` (`ops/main-only.sh`).

**Harness trees and their proof.** The prebuilt release also carries the harnesses an agent runs in, `harness-trees/<name>/<version>/` for `fake`, `pi` and `claude` at the
commit's pins: staged once on the build box by `ops/harness-stage.sh --release` (downloads checked against the pins, kept in `BUILD_HOME/harness-dl`), with every file 0755 or
0644 so that the tree hash (which covers modes) is the same on every target. `harness-trees/SHA256SUMS` lists every file; `release-recv.sh` checks it as it checks `bin/`.

```
HARNESS_PROVER='sudo -A -u ao_ci -H flock -o -w 300 /srv/ao_ci/ci.lock env PROVE_STACK_UP=1' ops/release-build.sh --prove <out dir> [commit]   # or --prove=fake: only fake must be proven
# as a login: SUDO_ASKPASS set (sudo -A); as root, `sudo -n` in place of `sudo -A` (ops/autodeploy.sh:89); the flock and PROVE_STACK_UP=1 are what pi and claude need (ci/harness-proof/prove-release.sh:14)
```

`--prove` runs the contract suites on exactly those bytes, as the CI user, through the release's own `ci/harness-proof/prove-release.sh`: `fake` with
`ci/harness-contract/run.sh` (rootless podman, no network, no lock), `pi` and `claude` with `ci/harness-contract/real.sh` against the fake provider (no model, no cost; it needs
the CI stack up, which is the box's CI step at release time). The proofs go to `harness-trees/PROOFS.json`, keyed by tree hash, and `ci/gates/harness-proof-matches.sh`
fails the build unless each harness that must be proven has a passing proof of exactly its bytes. Without `--prove`, `PROOFS.json` is the commit's own `harness/PROOFS.json` (every tree must match it), or `[]` with `--unproven`, and then the trees ship unproven.
On the target, `ops/deploy.sh` copies each tree to `$APP_HOME/harness/<name>/<version>/` (modes kept) and runs `ao harness install DIR --proof PROOFS.json --current`: a tree
is proven only when its hash is a proof's, so a fresh product install can run an agent on a proven harness with no download and no test. Setup's harness box says
"proven by release X's CI, <day>", or names both hashes when a tree differs from the one the release proved. A release without trees (the source release production's
update button builds) records `harness/fake` as before.

**Making the published copy.** `harness/PROOFS.json` is not on our private main: `ops/public-copy.sh <release tar made with --prove> <empty dir> [commit]` writes the commit's tree and that file
(the release's `harness-trees/PROOFS.json`) into the directory. It refuses a release of another commit, one that is not `KIND=main`, one without a passing proof of exactly the bytes of every tree it
carries, and a directory that is not empty; then it runs the copy's `ci/gates/private-values.sh` and `ci/gates/secrets.sh` (the second needs gitleaks at the pin, and says NOT RUN without it).
It makes no commit and pushes nothing. The proofs name our release and the day our CI ran them (`release`, `ran_at`); on a stranger's Setup page they read "proven by release X's CI, <day>" (X is
our release's version, not the version of the stranger's own build).

## 3. Install (as root on the target)
```
cd <the four files> && sha256sum -c paranoia-<commit>.SHA256SUMS \
  && { cat paranoia-<commit>.meta release-recv.sh paranoia-<commit>.tar; } | sudo bash -s
sudo bash /usr/local/lib/paranoia/<commit>/ops/install.sh --access local      # or --access tailscale --tailscale-authkey <file> --box
```

`release-recv.sh` refuses a tarball whose sha256 is not the `.meta` one, and a prebuilt tree whose `bin/` is not exactly `bin/SHA256SUMS`. Nothing is built and nothing is
downloaded for Go. The install prints one `install: [time +s] <phase>` line per phase and `RESULT` lines, and ends with:

- **The vault's keys, once.** The run that made the OpenBao vault prints a block marked `PARANOIA VAULT KEYS: SHOWN ONCE` with the recovery key and the static seal key. Store
  both off the machine. Later runs print `RESULT keys=shown at <time>`. The recovery key stays in `/root/openbao/init.json` (root only) and the seal key in
  `/etc/credstore.encrypted/openbao-static-key.cred` (it decrypts on this host only). A restore on a new machine needs the seal key (`--restore ... <seal key file>`). The keys go
  to the console and not to a page, so no process but root ever holds them. If the output was logged to a file, delete that file once the keys are stored.
- `RESULT first_run=`: one line saying what to do with the address below. The install makes a one-time token (`ao admin first-run-token`; only its hash is stored).
- `RESULT access_url=`: the one address the owner opens (the line holds only the URL; the way to reach it is said on the `install:` line above it), and for `--access local` the SSH tunnel to it. On a fresh install it ends in `/first-run?token=...`: the page asks for a password twice, creates the owner account, signs the owner in and spends the token (it works once and expires after 24 hours). Once an owner exists the link never works again and `access_url` is the plain address. For a lost password the CLI stays: `ao admin set-password owner`.

A second run of the same release changes nothing: it says what is there (`deploy=skipped`, `hms_restarted=no`, `squid_unit=same`, ...). The timer `ao-watchdog.timer` is enabled only when its unit is first written: a timer turned off stays off. The nightly full run is no timer: it is the Forgejo workflow `nightly`, off until the owner enables it (Actions → nightly → Enable).

## 4. Upgrade
Receive the new release as in section 3, then run its `ops/install.sh` (no options needed: the choices are recorded). On a product install, a release that is not the deployed
one is deployed by `ops/deploy.sh`, whose first step is the backup (`ops/backup.sh`: the `ao` schema with `pg_dump -Fc`, both binaries, the revision, into `/root/fn-backup/`,
the 10 newest sets kept). The install prints `RESULT upgrade=<old>-><new> backup=<dump>` and `RESULT rollback=`. On a dev box an upgrade is `ops/deploy.sh` (or Settings,
Update), as before.

**An install with the memory service connected needs a release that carries it.** Build that release with a checkout of harness-memory:
`HMS_REPO=<checkout of harness-memory> ops/release-build.sh <out dir>`. The build's `RESULT memory_service=` line says `included` or `missing`. A release without it is refused
before anything is changed (exit 3, "nothing was deployed"), by `ops/install.sh` and by `ops/deploy.sh`.

**An update switches whole versions.** `ops/deploy.sh` lays the new release out whole (programs, scripts, seed, harness trees, connectors, settings files and units) in
`/usr/local/lib/paranoia-live/<install>/versions/<commit>-<time>/`, and one link, `current` beside `versions/`, names the version in use. The units and settings files point
through `current`, so the switch and the way back each replace that one link. The current and the previous version are kept; older ones are removed once no run is live. Too little
disk space for another version is refused before anything is changed (exit 3). So is an install whose record of what runs names another revision than `/healthz` answers, unless the current
version's own `REVISION` is what answers: then the record is put right and the update goes on. Otherwise the refusal names the command that sets the record. A harness is carried into the new version only when its record names a tree inside the version's harness trees or the
install's own harness directory; any other is left out and said on the terminal, and its record stays as it was.

An update that stops or fails says what it found, on the terminal and, for production, on Settings, Update Paranoia: "nothing was deployed" when it stopped before the first
change; otherwise the step, the revision that answers now, whether the database was restored (and from what time on writes are lost) and any part that could not be put back.

## 5. Rollback
- **An upgrade that fails or stops before its health check passed ends on the previous version** (`ops/deploy.sh`): a failing step, Ctrl-C, a closed terminal or a TERM puts
  back the version that ran, restarts it and checks its health. If the upgrade applied a migration that is not additive, the database is first restored from that upgrade's backup
  (what was written after the backup is then gone, and the words say to which time it was restored); after additive migrations no row is touched. Either way it exits nonzero.
  The harness records, the egress proxy and the vault's layout go back too; a part that could not be put back is named.
- **A killed upgrade, or a server that restarted or lost power half way,** leaves a mark (`/usr/local/lib/paranoia-live/<install>/mark`). `paranoia-settle.service` acts on it
  before the app and the broker start: the previous version is put back first, and they do not start if that cannot be done. The update button and the next upgrade settle it
  too. The egress proxy and the vault's layout are put back and the memory service is restarted once the services have started; the words name what was not. After an upgrade by hand that was killed while nothing restarted, do it yourself (an instance has `<install>` = its name, production `app`):
  `sudo bash /usr/local/lib/paranoia-live/app/settle.sh full`. Settings, Update Paranoia and `systemctl status paranoia-settle` say what it found.
- **After a healthy upgrade**, the way back is the previous release, which `release-recv.sh` keeps (`/usr/local/lib/paranoia/<old commit>`, the 5 newest and every one in use):
  `sudo bash /usr/local/lib/paranoia/<old commit>/ops/deploy.sh`. That works when every migration since was additive (the old binary reads the newer schema; `/healthz` says
  `schema_ahead_additive`). Otherwise restore the upgrade's backup first, with the app and broker stopped:
  `{ echo 'DROP SCHEMA ao CASCADE;'; pg_restore -f - /root/fn-backup/ao-<time>.dump; } | sudo -u postgres psql -d agent_orchestrator -1 -v ON_ERROR_STOP=1`, then the old
  release's `ops/deploy.sh`. Data written after the backup is lost; the OpenBao vault and hms are not part of this backup (see section 6).
- **Going back by hand once the newer version has been in use** can need a step first, also when every migration was additive: rows the new version wrote may mean nothing to the old
  one. Read the head of each migration above the old release's schema (`migrations/`, the comment and its `-- down:` lines). From 2.4 back to 2.3: run the `-- down:` lines of 0760, or
  cards that were closed count as Qualified again; and put back a version of each workflow without steps decided per card and without "Made by" (0764), or the old engine cannot read it. The way
  back an update takes by itself needs none of this: nothing was used yet.
- **Which migrations are additive.** Each migration file from 0720 on says so in its first line (`-- compat: additive` or `-- compat: breaking`, gate
  `ci/gates/migration-compat.sh`). A previous binary starts on what an additive migration adds and does not read it; the head of the file says what to undo when it has been used. A config export made by a newer release can hold files or keys an older release's import refuses: export again after
  rolling back. How each integration is set up in the GUI: `docs/integrations.md`.

## 6. Restore on a new machine
What to take on the old machine, as root (each step only reads the live install):
- `ops/backup.sh` (the `ao` schema with `pg_dump -Fc`, both binaries, the revision, into `/root/fn-backup/`). By hand, `AO_BACKUP_KEEP=11` keeps it from pruning a set
  (the next deploy prunes back to 10).
- A raft snapshot of the vault with the backup AppRole (`/root/openbao/backup-role-id`, `backup-secret-id`; the secret on stdin): `bao operator raft snapshot save <file>`.
- `ops/config-export-live.sh` (the config files, read only by grant).
- The static seal key (32 bytes: the `PARANOIA VAULT KEYS` block, or `systemd-creds decrypt --name=static-key <cred> -` on the old host), the vault's `admin-role-id` and
  `admin-secret-id`, and its seal key id (`current_key_id` in its `openbao.hcl`; `ao-static-1` for a vault the installer made).

**The nightly backup is not enough by itself.** `ops/nightly-backup.sh` (every night, kept on this disk and, once you add the credential `backup-offsite`, off the machine) holds both
databases and the database roles, a sealed snapshot of the vault, Forgejo's data and config, `/etc/ao_app` and the memory notes. It does not hold:
- what opens the vault snapshot: the seal key, its key id, and the vault's `admin-role-id` and `admin-secret-id`. Without the seal key the snapshot cannot be opened;
- the password of the backup itself: it is in the vault (`agent_orchestrator/services/backup`, field `restic_password`), so it is lost with the machine;
- the projects' git repositories (`/srv/ao_app/git`), artifacts and the skills repository.

Keep the first two off the machine from the start. `ops/install.sh --restore` does not read the nightly backup: take the vault snapshot and the dumps out of it with `restic restore`, make
the config directory with `ops/config-export-live.sh` while the old machine still runs, and restore Forgejo by hand. A rebuild from the nightly backup alone has not been tested end to end.

On the new machine, a fresh OS, after `release-recv.sh`:
1. `ops/install.sh --restore <config dir> <snapshot> <seal key file> --bao-admin <dir> [--seal-key-id <id>]`: the vault is restored into the new OpenBao (a restore goes into a
   fresh install only) and the config is imported. A workflow saved before an evidence kind was retired is imported as it is, and the import says so: its gate
   cannot pass until Update from template (no run can attach that kind any more).
2. Card history (cards, runs, history, users) is in the dump only: stop the app and broker (`systemctl stop ao ao-broker`), then the dump restore of section 5, then this
   release's `ops/deploy.sh` (it migrates a dump of an older release forward).
3. The users and their password hashes come with the dump, so sign in with the old password (no first-run link is made: an owner exists).

Not in any of these: hms memory (`/srv/ao_hms`), the skills repository (`/srv/ao_app/skills`, the import says "skills were not restored"), the projects' git repositories
(`/srv/ao_app/git`), artifacts, `/etc/ao_app` (rendered again by the deploy, but `never-hosts` is the owner's) and Forgejo's data.

## 7. A public address (not supported)
The installer never opens Paranoia to the internet, and no release is tested that way. If you want a public address all the same, you need both of these, on the same machine:
- **A reverse proxy with https** in front of `127.0.0.1:8310`, for example Caddy, which renews its own certificates. It must pass the original `Host` header (a write is accepted only from
  the page's own address), and set `X-Forwarded-For` and `X-Forwarded-Proto` itself instead of passing on what the client sent. Paranoia believes these two only from a proxy on
  loopback: they decide whose failed sign-ins are counted, whether the session cookie is marked Secure, and the scheme of the OAuth callback address a page shows.
- **A login service with a second factor** in front of the page, such as Cloudflare Access or Authelia. Paranoia's own sign-in is a password only.

Not tested with such a login service: signing in, the live pages (server-sent events), and the callback of a tool server's OAuth sign-in. Keep the vault, the broker, ntfy and the bundled
Forgejo private; only the GUI needs an address.
