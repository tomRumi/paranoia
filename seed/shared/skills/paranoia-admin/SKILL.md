---
name: paranoia-admin
description: Use when the owner asks how to do something in Paranoia's own GUI (where a page is, how to add, change, rename or remove a credential, how backups and phone alerts work, how to restore). Gives the exact menu paths and screen labels, so the answer needs no code reading.
---

# Running Paranoia from its GUI

Quote the screen's words exactly, as below. When you are unsure a label is still current, open the page and read it; never describe a menu from memory or from code comments. Where this file and the screen differ, the screen wins: say so to the owner and propose a card that corrects this file.

## Where things are (the sidebar)

| Group | Items |
|---|---|
| Work | Inbox, Board, Decisions, Chat |
| (no label) | Projects, Workflows, Agents |
| Resources | Models, Tool servers, Memory, Code hosts, Credentials, Skills, Defaults for new projects |
| Operate | Runs, Health, Activity |
| Footer | Setup, Settings |

- **Settings** opens the **Limits** page. From there: **Update** (deploy a new release) and **Export or import** (configuration).
- **Health** lists every alert. Its **Settings** link opens **Notifications and phone**.

## Credentials (Resources → Credentials)

Values live only in the vault. The page shows names, fields, versions and who uses each one, never a value.

**Add:** **Add a credential**, then fill in:
- **Name:** lower-case letters, digits and single hyphens, up to 40.
- **Scope:** **Shared by every project**, or **Only project <name>**.
- **What it is for:**
  - **Tool:** Paranoia adds it to calls to a tool server or connector; agents never see it.
  - **Secret file:** a file at `/run/secrets/NAME` in every run of the environments that pick it. The agent and its tools can read it.
- **Only connectors, code hosts and skill-source fetches may use it (never a run; for a tool credential only)**: tick it for anything an agent must never use.
- **Fields:** one field named `value` is the usual; a login has `username` and `password`. Use **Add field (up to 8)** for more. Values are write-only.

A model provider's key is not made here: it goes on its provider's page (Resources → Models).

**Change…**, on a credential, opens:
- **Rotate**, per field: writes a new version. The old one stays in the vault as the previous version; runs already started keep the value they were given.
- **Check:** asks each user of the credential (a tool server, code host, model provider or skill source) to run its own check, and shows each answer. A credential nothing uses has nothing to be tried against; the page says so. The backup's `backup-offsite` is read only by the nightly job, so its Check has nothing to try: the backup status shows whether it works.
- **Duplicate as Secret file…:** a copy of a Tool credential as a Secret file.
- **Remove…:** opens the remove dialog, below.

**Remove:** the dialog lists what holds the credential ("Held by these").
- For each holder, **Move <holders> to another <credential>** with **Pick one…**.
- **Release all and remove** frees them instead.
- Remove waits while a run is using it ("A run is going with it").
- The value is destroyed in the vault, every version, for good.

**Rename:** there is no rename. Do it in two steps:
1. Add a credential under the new name, with the same scope, kind and fields. Retype the values: they are write-only.
2. On the old credential, **Change… → Remove…**. In that dialog, **Move <holders> to another <credential>** moves the holders to the new credential as part of the removal: nothing has to be moved beforehand.

## Memory (Resources → Memory)

Paranoia works without a memory service. The memory service is harness-memory (hms), a separate product; with it, agents keep notes per project and per agent and share the factory's facts.

- Whether one is connected: Resources → Memory. Without one, the page says "No memory service is connected".
- To connect it, the owner presses **Connect harness-memory** on that page. You can do the same with `memory_connect` (integrations switch). Suggest it to the owner first; it restarts the app.
- The box installs it from the running release and deploys that release again. It waits while any agent run is live (your own turn counts). Read the outcome with `updates_deploy_status`, or on Resources → Memory.
- If the page says the box takes no requests from the page, root must run `ops/memory/attach.sh` of the running release.

## Backups

- **When:** every night at 03:20 UTC, a root job on the box (`paranoia-backup.timer`, script `ops/nightly-backup.sh`).
- **What:**
  - both Postgres databases (Paranoia's and the code host's) and the database roles;
  - a snapshot of the vault;
  - the code host's data and configuration;
  - Paranoia's configuration (`/etc/ao_app`);
  - the memory notes, where a memory service is connected.
- **Where:** restic repositories, encrypted. One is on the box (`/var/backups/paranoia/ao/restic`). A second is off the box once the owner adds the credential below.
- **How long:** **Settings → Limits**, **Daily backups kept** (default 14) and **Weekly backups kept** (default 8). The same rule applies on the box and off it, and the next nightly run reads it.
- **Off-box target:** a credential named exactly `backup-offsite`, with:
  - Scope **Shared by every project**, kind **Tool**, the connector-only box ticked;
  - three fields:
    - `repository`: `s3:https://<the bucket's S3 endpoint>/<bucket name>`. It starts with `s3:`, ends with the bucket name, and has no trailing slash.
    - `access_key_id`
    - `secret_access_key`

  Use an S3 user with read and write on that one bucket, not a cloud API token. Turn bucket versioning on, so a compromised box cannot erase the off-box history.
- **The repository password:** made by the first run, at vault path `agent_orchestrator/services/backup`, field `restic_password`. The owner must keep a copy outside the box: after losing the box, a restore is impossible without it.
- **Outcome:** `/var/lib/paranoia/backup/ao.json` (`ok`, `step`, `error`, `snapshot`, `offsite`). A failed run raises the alert "The nightly backup failed at step …". No run finishing in 26 h raises "No nightly backup has finished in 26 h".
- **Restore:** root on a box with restic does this; the agents never do.
  1. `restic -r <repository> snapshots`, then `restic restore <id> --target <dir>`.
  2. The databases come back with `pg_restore`, from the `.dump` files under the `stage` folder.
  3. The vault comes back with `bao operator raft snapshot restore`. It opens only with the vault's seal key, which is not in the backup: the owner keeps the key block that the installer showed once.
  4. The code host's tree is copied back as it is.

  No restore drill has been run yet.
- **Not in it:** the vault's seal key and admin logins, the repository password above (it is only in the vault), the projects' git repositories (`/srv/ao_app/git`), artifacts and the skills repository. A rebuild from the nightly backup alone has not been tested end to end, so never tell the owner that it is enough by itself (`docs/install.md`, section 6).

## Alerts and the phone

- Every alert is listed on **Health**. Each one opens once, and resolves by itself when its cause clears.
- Causes include:
  - the engine;
  - readiness (disk, vault, egress proxy, memory service, broker);
  - CI, slow cards, the watchdog;
  - the backup;
  - host memory and out-of-memory kills;
  - failed system units;
  - the box check (below).
- **Health → Settings → Notifications and phone**, section **Push to phone**: one box per cause. Unticking stops that cause's pushes; the alert still shows on Health.
- **When the app is down:** a watchdog outside the app checks it every minute and pushes through the broker. If the broker is down as well, nothing can reach the phone.
- A failed deploy reaches the phone from the deploy itself, not from an alert.

## The box: checks, updates and reboots

The box check runs as root 3 minutes after every boot and then hourly, and changes nothing. Its outcome is the **box** alert on **Health** (and in `get_health`), with a phone switch like the others. It is red when one of these fails:

| Check | Red means | What to do |
|---|---|---|
| reboot | a newer kernel is installed, or packages ask for a reboot | Tell the owner: a reboot needs their word. Name the kernel and the reason from the alert. |
| updates | apt has package upgrades pending | Tell the owner how many and which. The nightly unattended upgrade only takes security fixes; the rest needs a root session. |
| services | an enabled service or timer is not running, or a unit failed (the app's, the CI's, the admin's user units included) | Read its journal (`read_journal` for the app's units). Report the unit and the last error lines to the owner; a root session restarts or fixes it. |
| tailscale | the tailnet is down or this machine is offline in it | Urgent: the GUI and SSH are reachable only over the tailnet. Tell the owner; the hosting provider's web console is the way in. |
| served | a tailnet address is served but nothing listens behind it | Name the address and the port; the service behind it is down or was removed. |
| exposure | the firewall is off, does not drop incoming, an allow rule is open to the whole internet, or a container port is published past it | Urgent: tell the owner which rule or port. Closing a port is the owner's call. |
| bounds | a long-running unit (ao, a Forgejo runner, ollama) has no memory bound live | A root session reruns that unit's installer from the deployed release. |

What the box check does not cover, because the app already does: the vault, the egress proxy, the memory service, the broker, the disk, host memory and the nightly backup (their own alerts).

The DO has no root on the box. It reads, explains and tells the owner; the owner, or a root session they start, acts. A reboot ends every Claude session on the box; the box check after the boot is the proof that everything came back.

