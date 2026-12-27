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
4. A run with no card (a chat turn, a deputy check) finds the code of the project it is about in `/work`, read-only, at the newest commit of the base branch: the chat's project, else the project
   the chat starts runs for, else the checked card's. The code host is asked at each turn and waited for at most 30 seconds; when it does not answer, the newest copy this box has is shown and said
   to be possibly old. A chat about no project, and an agent with open web access other than the deputy-owner, gets an empty `/work` and is told why. The deputy-owner also has Paranoia's own
   source, the release the app runs, in `/paranoia` in every run. Nothing written is ever taken back, and there is nothing to set.

Paranoia hands the bot token to the connector only; agents never see it.

### Numbered files

A repository whose files take a running number (`migrations/0012_name.sql`) says so in `.gitattributes` on the base branch: `migrations/*.sql numbered`. From then on, when Paranoia brings the base branch into a card's branch and a new file of the card has a number that the base holds, or a lower one, the file gets the next free number in its folder. On the lines the card wrote, the file's name (with or without its ending), `migration 0012` and `version=12` follow. Nothing else is changed, so write those forms and not the bare number. A bare number in a document, a comment or quotes, a renamed or removed file of the base branch, or two new files with one number stop the update: nothing changes and the card goes back with the reason. Without the line, the update is git's own merge.

### The required check

Make the project's check required on the base branch, in the code host's branch protection. Without it, a commit that has no CI file passes as if it were green; the card's history then says that no checks ran. The order: first a card with the CI job is merged with its CI green, then the owner or a repository admin sets the check required; Paranoia has no action for it. Require one job that always runs and sums up the others, never one that can be skipped. A code host that offers no branch protection leaves this gap open.

### The log of a red job

When a project's checks are red, the engineer gets each failed job with its link and the end of its log. GitHub gives job logs over its API, so nothing is needed there. Forgejo's API
gives none: a job's log is there only when the job posts its end on the pull request itself. The bot token needs `read:issue` to read it. To post it, write the output to a file in the
steps that can fail (`set -o pipefail; make test 2>&1 | tee ci.log`) and add this as the job's last step:

```yaml
      - name: the end of a red log goes on the pull request
        if: failure() && forgejo.ref != 'refs/heads/main'   # main: the base branch, which has no pull request
        env:
          TOKEN: ${{ forgejo.token }}
          API: ${{ forgejo.server_url }}/api/v1/repos/${{ forgejo.repository }}
          BRANCH: ${{ forgejo.head_ref || forgejo.ref_name }}   # on pull_request, ref_name is the request, not its branch
          SHA: ${{ forgejo.event.pull_request.head.sha || forgejo.sha }}
          JOB: test
        run: |
          auth() { printf 'Authorization: token %s' "$TOKEN"; }
          pr=
          for i in $(seq 20); do
            pr=$(auth | curl -fsS -H @- "$API/pulls?state=open&sort=recentupdate&limit=50&page=1" | jq -r 'first(.[] | select(.head.ref == env.BRANCH) | .number) // empty')
            [ -n "$pr" ] && break
            sleep 15   # the pull request may not be open yet
          done
          [ -n "$pr" ] || { echo "no open pull request for $BRANCH"; exit 1; }
          tail -n 200 ci.log | tail -c 10000 | jq -Rs '{body: "<!-- ci-log sha=\(env.SHA) job=\(env.JOB) -->\n~~~~~~~~\n\(rtrimstr("\n"))\n~~~~~~~~\n"}' > ci-log.json
          auth | curl -fsS -o /dev/null -H @- -H 'Content-Type: application/json' --data-binary @ci-log.json "$API/issues/$pr/comments"
```

- The job's image needs `bash`, `curl` (7.55 or newer) and `jq`; many language images have no `jq`.
- `JOB` must be the job's name as Forgejo shows it (the job's `name:`, else its key).
- A log written to a file is not masked: whatever the output holds is posted on the pull request, so it must hold no secret.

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

### An SSH server held to a list of commands

An SSH server runs **Any command**, or **Only these commands**: one command per line, a program and its arguments. A word stands for itself; `{file under /folder}`, `{one of a, b, c}`,
`{number}`, `{text}` and `{database query}` each take one argument. A call that is not on the list reaches no host: the run's log has it as refused, with the reason. A change counts from
the next call. Only the owner changes a list, on the server's page. A command that needs a pipe, a redirect or a variable goes into a script on the host, and the list allows the script. A call writes `*`, `?` or `~` in quotes; they reach the program as typed.

The list does not hold these; set up the host for them:

- A link inside an allowed folder can lead out of it: use an SSH user with read-only rights.
- The agent names the user and the host: let the key open only the intended user, and list only the intended hosts in `known_hosts`.
- A database query is not judged: use a database user that may only read.
- `{text}` may hold anything: never give it to a program that runs what it is given (`sh -c`, `psql -c`, `mysql -e`, `awk`).
- The login shell of the SSH user must be sh, bash, dash, ksh or zsh.

A release before this one cannot connect to a server with a list.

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
