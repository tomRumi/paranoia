# A project's runtime config: what its runs get

What every run of a project is given is kept as the project's runtime config: one versioned record, shown on three of the project's tabs. Its parts are
registered once under Resources (`docs/integrations.md`) and only picked here, so nothing below needs a shell. The words in quotes are the pages' own, and the words in bold are
their buttons, fields and headings. `web/screens/environment/docs_test.go` holds this file to the pages: a page that renames a button turns that test red until this file follows.

Each tab saves its own part as one new version and keeps the others as they are: the next run uses it, a run that is going keeps the version it started with. **Versions** lists them,
each with its note (**Note of this version**). The old address `/projects/<slug>/environment` answers a redirect to the Container tab, and `/environments` to Defaults.

## Container (`/projects/<slug>/container`)

The tab starts with **At a glance**: what is set and what is missing (the image, the tool servers the steps call), each missing part with a link to its field. The form has one box per
part: **Image**, **Limits**, **Build caches**, **Tool servers**, **Skills** and **Harness**. **Save as a new version** saves them.

1. **Image**: the image every run of the project starts from, pinned by its digest. It is built, or an image on this box is pinned, on **Image…** (below).
2. **Limits**: memory, CPUs, processes, the browser profile and whether dangerous tools are allowed in read-write runs.
3. **Build caches**: **Folders** (one per line, below `/state`) and **Fill command**, both empty by default. See [Build caches](#build-caches).
4. **Tool servers**: under **Which tool server answers when a step asks for one**, one select per slot a step of the workflow names (no slot name is typed). Pick a server registered under
   Resources, Tool servers, or **None: this project has none**: those steps then run without it, and every page that shows the plan says so. A slot not answered yet
   (**not answered yet**) keeps the project from being turned on. The slot `target` has no select: a step that names it gets the project's targets, which are on the **Targets** tab. Then the
   ticks of **Every run of this project also gets**: servers given to every run of the project. A server started inside the run (stdio) is given only when the image carries it; the form says when it does not.
5. **Skills**: tick the skills, each from a skill source at its commit. Two skills with one name cannot both be ticked (a run gets one folder per name under `/skills`). The role
   skills chosen on each agent are named below the ticks.
5. **Harness**: the harness, provider and model of each agent, chosen on the agent's Config, shown here so the whole run is on one page.

## Build caches

Without this setting every agent of a project builds its own cache under `/state`, often a gigabyte each. With it, Paranoia keeps one base per project and every run reads it.

- **Folders**: the folders a build writes its cache to, such as `/state/<tool>/cache`. A clean path below `/state`, not `/state` itself or `/state/home`, none inside another. Folders and command are set together.
- Only Paranoia fills a base, in a container of the project's image with main at `/work`, the folders empty, the project's websites and a run's limits, and no secret, tool server or agent's file. The command comes from this setting, never from the repository. It has 30 minutes. It runs at once after the folders, command or image change, otherwise when main has moved and the last fill is 6 hours old. One fill runs at a time on the box; none runs while CI is testing or the disk is full.
- In a run each folder is the base underneath and the agent's own layer on top. No agent can write into the base. A newer base starts an empty layer. Without a base (not filled yet, the fill failed, another image) the run starts as without the setting. What an earlier run left in the folder itself is deleted.
- Layers go when the card is Done or a newer base is published, a base when no run uses it, everything when the setting is emptied.

The tab shows under the fields the base's commit, age and size and what the agents' layers take together, or why there is no newer base.

## Websites (`/projects/<slug>/websites`)

The **Network** box: the websites the agents may open (**websites the agents may open**), one per line with ro, rw or both. The never list (Settings) wins over it. The address of each
target is added to a run's list by itself.

## Secrets (`/projects/<slug>/secrets`)

The **Credentials** box: **Secret files** are the project's secret-file credentials, each a file under `/run/secrets` that the agent can read; tick **also in read-only runs** for
a step that runs read-only. **New credential…** makes one and comes back. **Tool credentials** (added by Paranoia on each call, never seen by the agent) and **Model
provider keys** are shown, not chosen here.

## Defaults for new projects (`/integrations/defaults`)

The template's runtime config, which a new project starts with a copy of, in one form with every part; the same form serves the system project's environment at
`/integrations/defaults/<name>`. Changing it changes no existing project.

## Image (`/projects/<slug>/environment/image`)

"The one image every agent of this project runs in."

**Start from** a shipped stack (runtime: what every real harness needs; browser: runtime with a headless browser and its tool server) and add the project's own part, then
**Save and build**. A build's page offers **Pin this build**: the environment then gets a new version holding that build's image. **Use an image on this box** with **Pin it**
pins an image built elsewhere. Nothing is rebuilt or switched by itself.

## What each run gets (`/projects/<slug>/environment/plan`, **What each run gets…**)

"One block per step of the workflow: what a run of that step would be given if it started now."

Each block shows **Runs in** (the environment version, the image digest and the harness), then the network, tool servers, skills and credentials of that step, with the
reason for each. A problem (a slot not answered, a server the image does not carry) is listed first in its block with a link to the field that fixes it; with none the page
says **No problems**.

## What this run got (each run's page)

When a run starts, its grant records the plan on the run: "A later edit of the environment does not change it." The run's page shows that plan under **What this run got**, and
beside it **Received**: what the launcher gave the run (the image, the skills it mounted, the network hosts) and, once the run has ended, what the harness reported (the fake
harness as seen in the container, claude from its own init event, pi as passed). The page then says **Matches the plan**, or each difference in words, **Planned and not
received:** or **Received and not planned:**.

A skill whose SKILL.md says `user-invocable: false` is loaded by claude without being listed in its init event. The launcher reads that line from the skill source's copy on
this box, so such a skill is no difference: the page names it under **Given and not listed by the harness:**.

## Config export

`envs/<slug>.json` holds the environment's current version, its skills by qualified name and its slot answers (a server by name, or `"none"`). `projects/<slug>/settings.json`
no longer carries them; an export from before holds them there, and its import puts them into the environment.

## A full disk

At the disk line of Settings (the one from which new runs are refused), Paranoia looks every 2 seconds at what each live run has written since it started: its work and state folders, its outbox, its build cache folders, the volumes its image declares and the log of its output. A run that wrote at least as much as is still free is ended, and its card is Blocked and not retried by itself. Nothing it wrote is deleted: what it committed on the card's branch is taken into the project's repository, and what it left uncommitted stays in its workspace for the agent's next run on the card. After a run is ended, the others are counted again from that moment. When no run wrote that much, none is ended: new runs wait, and an alert names what takes the space.
