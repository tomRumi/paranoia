# Integrations: setting them up in the GUI

Everything a run reaches outside its own container is an integration, and each kind has one page under **Integrations** in the sidebar. That page is the only
place where the integration is added, checked and removed; every other page that uses one links there. The Setup page lists the five under **Integrations**. Nothing below
needs a shell: the installer brings the modules (the connectors under `CONNECTORS_DIR`) and the bundled Forgejo, and the GUI does the rest.

The words in quotes are each page's own first line, and the words in bold are its buttons and fields. `web/screens/integrations/docs_test.go` holds this file to the pages, so
a page that renames a button turns that test red until this file follows.

Order for a new box: Credentials can come first or be made from each form ("New credential…"); then a model provider, a code host, skill sources and tool servers in any order.

## Model providers (`/integrations/providers`)

"The services agents' models run on."

1. Under **Installed modules you can add**, press **Add** on a module (Claude, OpenRouter, or `fake-provider` on a test install).
2. Pick one of its ways to sign in, paste the key or token, and press **Save and check**. The value goes to the vault and is never shown again.
   For the Claude subscription there is **Sign in with Claude** instead: a page with a link to Claude and a field for the code Claude shows you. Paranoia gets the token,
   asks Claude one short question with it and saves it only when Claude answered. **Change the key** has the same button. Pasting a token made with `claude setup-token`
   stays possible; that way only the form of the token is checked.
3. On the provider's page, **Check now** asks the provider again; **Read the list from the provider** and **Add the ticked models** fill its models, or **Add model** adds one
   by its id. **Switch off** keeps the row and stops new runs from using it; **Remove** is refused while an agent uses it.

An API key or bearer token stays with the broker: the run's harness calls the broker's model route, which adds the key per request. A run whose key is in its
container may reach the module's hosts besides its environment's; a run whose key the broker holds reaches the provider only through the broker. A host on the never list is refused
at **Save and check**.

## Code hosts (`/integrations/code-hosts`)

"Where projects keep their repositories: a Forgejo (the one this box runs, or another), GitHub, or any other kind an installed module serves."

1. A product install with Forgejo registers the bundled one with its bot (`paranoia-bot`). For another host, fill **Add a code host**: **Kind**, **Name (default: the kind)**, the
   address and **Bot token (write-only: it is never shown again)**, then **Save and check**. The check names the bot and the token's scopes, or says what the host refused.
2. **Check now** asks the host again; a new token goes under **Change the bot token** (on the host's page); **Remove** is refused while a project uses the host.
3. On a project's Settings, **Pick a code host and repository…** opens the pick: choose the host, **Show its repositories**, pick one, and **Save and check**. The page then
   shows the connector's health and whether the host calls Paranoia's webhook (else the project is poll-only). A project configured by hand keeps working; **Configure by hand**
   goes back to it.
4. A run with no card (a chat turn, a deputy check) has an empty `/work` unless "Source it reads" is set on Settings, Deputy-owner (that page, not an Integrations page): a pick of the projects that hold a repository. With
   one named, `/work` holds that project's repository read-only at the commit this build was made from (main when the build knows none). The project keeps its own code host, token and
   webhook; nothing is made twice. Name the project that holds Paranoia's own repository and the deputy-owner reads the source of the app it runs. Nothing written there is ever taken back.

Paranoia hands the bot token to the connector only; agents never see it.

## Skill sources (`/integrations/skills`)

"The git repositories skills come from."

1. `local` is this box's own skills, given to every run at `/skills`. Its page lists them; open a skill's SKILL.md to edit it (a save is a new commit, which the next run mounts).
2. To add another repository, give its name, its https address, the **Branch** and, for a private one, a tool credential, then press **Add and fetch**.
3. **Fetch now** brings the copy to the branch's head; **Remove** is refused while an agent or a project lists one of its skills.

## Tool servers (`/integrations/tools`)

"A tool server is a program an agent can call to do things it cannot do alone, such as driving a browser."

1. Press **Add a tool server**: an HTTP server (its address and how it signs in, with a credential from the list) or a stdio server (the command, started inside the run).
   **Scope** makes it every project's or one project's own.
2. On the server's page, its Check button asks the server for its tools; the page shows what it answered.
3. A project's Environment form picks the servers its runs get: one select per slot a workflow step asks for (a server, or **None: this project has none**), then
   the ticks of **Every run of this project also gets**. **Remove** is refused while an environment or a slot uses the server.

## Credentials (`/integrations/credentials`)

"Every credential Paranoia holds: its name, who reads it, and whether the agent can see it."

1. **Add credential** with its **Class** (who reads it) and **Scope** (every project, or one), then type the value and save it. The page shows the vault's version and when it
   was written, never the value.
2. A credential is rotated in place; **Remove** is refused while something uses it, and the page lists what. **Make the second credential** copies a credential used in two ways
   into one of each class.
3. **Check** on a credential asks each thing that uses it (a tool server, a code host, a model provider, a skill source) whether it still works, and shows each answer; a credential nothing uses says so.
4. **Hide the ones Paranoia manages itself** leaves out the tokens the product makes for itself (memory, the webhook secret).

## When a Check fails

Every red Check says what happened and what to do, in plain words, and links to the page that fixes it. The raw text the service answered with (an HTTP status, a git or network error)
is kept behind a "Details" disclosure for debugging. Every **Remove…** asks first. The words come from one place (`pkg/domain/integrations/ownerwords.go`): an error class per kind of integration,
mapped to a sentence and its fix links; a connector names the class in its check answer (`class`), and where it does not the raw text is classed.

## Config export

Settings → Config export holds every integration as files: `providers/<name>/provider.json`, `code-hosts/<name>.json` (its token by name), `skill-sources.json`, `mcp/<name>.json`
and `secret-refs.json` (names and vault paths, never a value), and each project's code host and repository in `projects/<slug>/settings.json`. An import on a new box adds them
back; the values come back with the vault's restore (`docs/install.md` §6).
