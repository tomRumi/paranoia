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

**The wall around the CI user.** A card's workflow runs as `ao_ci` before anyone approved it. So `ops/forgejo/gates-runner.sh` (run as root, safe to run again) gives `ao_ci`
and the container ids of `/etc/subuid` no new connection to another machine of a private network (10/8, 172.16/12, 192.168/16, 100.64/10, 169.254/16, fc00::/7, fe80::/10),
and none to multicast or broadcast; a connection is refused at once (over IPv4 as "no route to host"). Open stay: the box's own addresses, loopback, the Internet, and port 53 of the box's resolvers that lie in those
ranges. The rules are `/etc/paranoia/ci-wall.nft`, loaded by `paranoia-ci-wall.service` before the network; the runner does not start without it, and the box check is red when
the table is gone. After a change use `systemctl reload paranoia-ci-wall`, not restart (a restart restarts the runner and kills its job).

On a box with Tailscale the installer also closes `/run/tailscale` to every account but root, because `tailscaled` would connect on a caller's behalf, past the wall: **any
other account, an admin's own included, then needs `sudo` for the `tailscale` command** (a Tailscale operator account too). `tailscaled` is not restarted. Do not give it a
proxy listener (`--socks5-server`, `--outbound-http-proxy-listen`): a CI job would pass the wall through it.

To undo: `rm /etc/systemd/system/tailscaled.service.d/paranoia-ci-wall.conf; systemctl daemon-reload; chmod 0755 /run/tailscale`. For the wall itself, take the
`Requires=paranoia-ci-wall.service` line out of `forgejo-gates-runner.service`, then `systemctl disable paranoia-ci-wall`, `nft delete table inet paranoia_ci`,
`rm /etc/paranoia/ci-wall.nft`.

**The branch where cards collect.** `ops/forgejo/repo.sh` (as root, with `FJ_URL` and `FJ_ADMIN_PASSWORD`) lets only the bot and the admin push or merge `next`
(`FJ_COLLECT`); a CI job's own token may otherwise push to it. Undo: delete that branch rule in Forgejo. An update of Paranoia runs neither script: root runs both once on a
server that was set up before them.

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
- **Tools:** bash, git 2.41 or later (with the history of the clone), curl, tar, gzip, sha256sum, openssl, jq, and GNU coreutils and findutils (`find`, `xargs`, `install`). No C compiler: the build is static Go.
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
  `/etc/credstore.encrypted/openbao-static-key.cred` (it decrypts on this host only). A restore from the nightly backup needs none of them (section 6): the backup holds the seal key. The keys go
  to the console and not to a page, so no process but root ever holds them. If the output was logged to a file, delete that file once the keys are stored.
- `RESULT first_run=`: one line saying what to do with the address below. The install makes a one-time token (`ao admin first-run-token`; only its hash is stored).
- `RESULT access_url=`: the one address the owner opens (the line holds only the URL; the way to reach it is said on the `install:` line above it), and for `--access local` the SSH tunnel to it. On a fresh install it ends in `/first-run?token=...`: the page asks for a password twice, creates the owner account, signs the owner in and spends the token (it works once and expires after 24 hours). Once an owner exists the link never works again and `access_url` is the plain address. For a lost password the CLI stays: `ao admin set-password owner`.

A second run of the same release changes nothing: it says what is there (`deploy=skipped`, `hms_restarted=no`, `squid_unit=same`, ...). The timer `ao-watchdog.timer` is enabled only when its unit is first written: a timer turned off stays off. The nightly full run is no timer: it is the Forgejo workflow `nightly`, off until the owner enables it (Actions → nightly → Enable).

## 4. Upgrade
Receive the new release as in section 3, then run its `ops/install.sh` (no options needed: the choices are recorded). On a product install, a release that is not the deployed
one is deployed by `ops/deploy.sh`, whose first step is the backup (`ops/backup.sh`: the `ao` schema with `pg_dump -Fc`, both binaries, the revision, into `/root/fn-backup/`,
the 10 newest sets kept; a file under one of those names is always whole, and a run that fails or is stopped leaves none). The install prints `RESULT upgrade=<old>-><new> backup=<dump>` and `RESULT rollback=`. On a dev box an upgrade is `ops/deploy.sh` (or Settings,
Update), as before.

**An install built from a release on GitHub updates with one press.** A release built from a clone of `https://github.com/<owner>/<repo>` records that address
(`UPDATE_FROM`), and its Settings, Update Paranoia page asks GitHub for the newest release: it shows the running version, the newer one with the release's text, or
that GitHub could not be asked. The page holds no token. A press makes root ask GitHub again, fetch the source, build it on this server (`ops/release-build.sh`, no
harness is run), and deploy it with `ops/deploy.sh` (backup first, the previous version back when it fails).

- **The press gives that repository's code full rights on this server.** Whoever can publish a release there is trusted with the machine. Nothing is fetched without a press.
- Root installs only what GitHub calls its newest release, the one the page showed (tag and commit), on the repository's `main` and newer than what runs.
- It needs `git`, `jq`, about 3 GB free in `/var/tmp` and the network access section 2 lists for the machine that builds.
- The memory service is built from `<owner>/harness-memory` on GitHub at the release's pin; another address: `AO_HMS_SRC_URL=<url>` in the install's `instance.env`. If that source cannot be
  fetched and the service is connected, nothing is installed.
- GitHub answers about 60 unauthenticated requests an hour for one address; at the limit the request waits and starts by itself.
- **An install of 2.4 has no such page yet:** update it once by hand, with the steps above, from a clone of the release's tag. Every later release is one press.

**An install with the memory service connected needs a release that carries it.** Build that release with a checkout of harness-memory:
`HMS_REPO=<checkout of harness-memory> ops/release-build.sh <out dir>`. The build's `RESULT memory_service=` line says `included` or `missing`. A release without it is refused
before anything is changed (exit 3, "nothing was deployed"), by `ops/install.sh` and by `ops/deploy.sh`.

**An update switches whole versions.** `ops/deploy.sh` lays the new release out whole (programs, scripts, seed, harness trees, connectors, settings files and units) in
`/usr/local/lib/paranoia-live/<install>/versions/<commit>-<time>/`, and one link, `current` beside `versions/`, names the version in use. The units and settings files point
through `current`, so the switch and the way back each replace that one link. The current and the previous version are kept; older ones are removed once no run is live. Too little
disk space for another version is refused before anything is changed (exit 3). So is an install whose record of what runs names another revision than `/healthz` answers, unless the current
version's own `REVISION` is what answers: then the record is put right and the update goes on. Otherwise the refusal names the command that sets the record. A harness is carried into the new version only when its record names a tree inside the version's harness trees or the
install's own harness directory; any other is left out and said on the terminal, and its record stays as it was.

**What runs is root's own record,** `/var/lib/paranoia/deployed.ao_app` (an instance: `deployed.ao_app_<name>`). `REVISION` in the app's home is only a copy: no update reads
what it says, so deleting or changing it skips no backup. An install that has that file and no record is refused before anything is changed; the refusal names the one command
that writes the record. Everything below the app's home is written as the app's account, so an update never follows a link planted there with root's rights; where such a link
is in the way, the update stops or says what it could not write.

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
- **From 2.5 back to 2.4, once 2.5 has been in use:** first turn the tasks "Weekly review" and "Curate memory" off (Settings → Deputy-owner): 2.4 would run both as plain prompts. Run the
  `-- down:` lines of 0768 after the old release is deployed: without them the deputy-owner's query tool can read the text of memory notes in curation sessions. 2.4 also takes a note the
  deputy-owner verified for one of yours. An SSH server with a list of allowed commands does not work in 2.4 at all; the down lines of 0771 turn it into one that takes any command, so remove
  its key first. The older vault layout lets the broker read the backup password again, and a backup made by 2.5 holds the vault's seal key. The way back an update takes by itself needs none of this.
- **Which migrations are additive.** Each migration file from 0720 on says so in its first line (`-- compat: additive` or `-- compat: breaking`, gate
  `ci/gates/migration-compat.sh`). A previous binary starts on what an additive migration adds and does not read it; the head of the file says what to undo when it has been used. A config export made by a newer release can hold files or keys an older release's import refuses: export again after
  rolling back. How each integration is set up in the GUI: `docs/integrations.md`.

## 6. Restore on a new machine
The nightly backup and its password alone rebuild an install: sign-in, projects, cards, secrets, the repositories (the code host's and the projects'), cards' files, skills,
your own connectors and the memory notes.

### Before the server is lost
- **Give the backup a place off the machine:** the credential `backup-offsite` (**Resources → Credentials**; fields `repository`, `access_key_id`, `secret_access_key`). Without it the
  only copy is on the disk that a restore is there to replace.
- **Keep the backup password in two places away from the server.** The first nightly run makes it. Read it as root:
  ```
  sudo bash -c 'export BAO_ADDR=http://127.0.0.1:8200; BAO_TOKEN=$(bao write -field=token auth/approle/login role_id=@/root/openbao/backup-role-id \
    secret_id=@/root/openbao/backup-secret-id) bao kv get -field=restic_password agent_orchestrator/services/backup; echo'
  ```
  The backup holds the vault and what opens it, so **this password and the storage's access open every secret in the vault**. Keep them as you keep the vault's keys.
- Keep the storage's repository address and access keys with it.

### The restore
On an empty server with a fresh OS, put a release on it (section 3, `release-recv.sh`; the same version as the old server ran, or a newer one), then as root:
```
sudo bash /usr/local/lib/paranoia/<commit>/ops/restore.sh
```
It asks for the repository, the password and the storage's access. It installs Paranoia with the old server's choices and puts the data back. If it stops, the same command goes on
from there. It refuses, before it changes anything, a server that has an install, a snapshot with a part missing (it names the newest whole one) and a release older than the one that ran.

Options:
- `--credentials <file>`: instead of the questions, a file of root's with mode 600 and the lines `repository=`, `password=`, `access_key_id=`, `secret_access_key=`.
- `--snapshot <id>`: this snapshot instead of the newest. Once the installing has begun, a run that stopped goes on with the same snapshot; for another one take another empty server.
- `--access local|tailscale`: not the access the old server had.
- `--tailscale-authkey <file>`: joins the new server to the tailnet. Without it, a server that is on no tailnet is restored with local access.
- `--ci-key <file>`: the CI user's public key, needed when the old install was a dev box.

### After it
The restore ends with what came back, what did not and what is left to do.
- **The agents start paused.** Look around, then turn Pause off (**Settings → Limits**). Turn it off on **one server only**: two that use the same model logins sign each other out.
- **Accept the server.** Until then the nightly backup stays on this disk, and nothing in the storage is written or deleted:
  ```
  sudo bash /usr/local/lib/paranoia/<commit>/ops/restore.sh accept
  ```
  The next nightly backup then saves to the storage again.
- **By hand:** the server's address and name on the tailnet, addresses stored under Settings that still name the old server, and the logins of your phone for the new notification server.
- **Project images** that are not on the new server are built in the background (`journalctl -u paranoia-rebuild-images`); an image without a recipe is named at the end.
- **Not in the backup:** run folders and unfinished workspaces, so what a run had not finished is lost.

## 7. A public address (not supported)
The installer never opens Paranoia to the internet, and no release is tested that way. If you want a public address all the same, you need both of these, on the same machine:
- **A reverse proxy with https** in front of `127.0.0.1:8310`, for example Caddy, which renews its own certificates. It must pass the original `Host` header (a write is accepted only from
  the page's own address), and set `X-Forwarded-For` and `X-Forwarded-Proto` itself instead of passing on what the client sent. Paranoia believes these two only from a proxy on
  loopback: they decide whose failed sign-ins are counted, whether the session cookie is marked Secure, and the scheme of the OAuth callback address a page shows.
- **A login service with a second factor** in front of the page, such as Cloudflare Access or Authelia. Paranoia's own sign-in is a password only.

Not tested with such a login service: signing in, the live pages (server-sent events), and the callback of a tool server's OAuth sign-in. Keep the vault, the broker, ntfy and the bundled
Forgejo private; only the GUI needs an address.
