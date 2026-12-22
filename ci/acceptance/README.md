# ci/acceptance: the first-run acceptance (design v3 §1)

`first-run.js` drives the GUI of a freshly installed instance through the §1 flow and records, per step, PASS or BLOCKED with the screen and what is missing, plus one screenshot (1280x900, deviceScaleFactor 1):

1. first-run / owner account, 2. sign in, 3. model provider (M3 PR 3b: Integrations → Model providers offers Claude, with the Max token by default and its words, and OpenRouter; the `fake-provider` test module is added on the page, Check now answers ok, and the agent config page offers it), 4. code host and bot, 5. a project from a template, 6. its environment (M4: on the one Environment form, every section present; the slot `target` shown read-only with a link to the Targets tab (the project's target of journey step 3.5b, with its own MCP server on the test tool server's address, answers it) and `playwright` answered None from its list, the form saying that the image does not carry the browser server; the fixture skill `acc-skills-<project>/acc-greet` of step 12 and the secret file of step 10, also in read-only runs; saved as one version and read back; then the plan page's block of the engineer's step `n6` is read), 7. agents, 8. a card placed, 9. the card reaches Done (fake harness and connector; on the project's Settings the owner first writes its goals, picks the `fake` connector and turns it on), 10. credentials (M3 PR 1b: a shared tool credential and a project secret file are added with values and show version 1; the Environment picker offers the file only; the tool credential holds the test tool server's public bearer `testtoken`), 11. tool server (M3 PR 4, M4: on Integrations, Tool servers the test tool server `TEST_TOOL_URL`, default `http://127.0.0.1:8314/mcp`, is added as an HTTP server signed in with step 10's tool credential and checked, and the check must answer ok; a stdio server of the project is added; the Environment tab offers both), 12. skill source (M3 PR 7: on Integrations, Skill sources the local source lists the shipped skills; the fixture repository `paranoia-bot/acceptance-skills` of the VM's bundled Forgejo is added with a tool credential holding the fixture's token, fetched, and its two skills `acc-greet` and `acc-review` are listed with their descriptions). 13. the project picks the code host (M3 PR 5: the repository `CODEHOST_REPO`, default `paranoia-bot/acceptance-app`, from the bot's list; the connector's health is green and the repository's webhook is made; Settings shows the host and the repository). Journeys 3 and 4 (step 3.8 of `journeys/j3-project.js`, `steps.js` createCodeHostRepo) do not use this fixture: the project's repository comes from the GUI, as a fresh owner gets it (a fresh install has no repository and the owner has no login on the bundled Forgejo): saving a repository the bot cannot push to is refused with a way to Create, then "Create a repository" (name prefilled from the project's slug) makes it with the bot, picks it, health green, webhook made. The fixture repositories of a test install stay for what needs one elsewhere (step 13 of this script, the skill source of step 12). 14. the config export holds the integrations (M3 exit: Settings → Config export's download names the provider, the code host, the skill source, both tool servers, the credentials by name and the project's code host and repository, and holds none of the values the run typed). 15. the install finished (`INSTALL_RESULTS`: the fresh install's RESULT lines; its last one must be `access_url`, which `ops/install.sh` prints only when every step before it passed; anything else is ERROR). 16. the run got what the page said (M4: the card's run of `n6`: its recorded plan, "What this run got" on its page, equals what the plan page said in step 6 for image, network, tools, skills and secret files; its page says "Matches the plan"; and what the fake harness received equals that recorded plan for skills, tools and secret files, so nothing undisclosed and nothing planned left out, with `acc-greet`, the test tool server and the secret file among it; what the product adds itself, such as the role's skill and the project memory servers, is in the plan and so no gap). Step 14 also checks that `envs/<project>.json` holds the skill and the slot answers (`playwright` as `"none"`; `target` is the project's target, not a slot answer).

A step keeps its number, not its place: the integrations run before the environment and the card, since the form picks from them. The order is 1-5, 7, 10, 11, 12, 6, 8, 9, 16, 13, 14, 15. Step 4 passes when Integrations, Code hosts lists a registered, checked host with its bot: a product install with Forgejo registers the bundled one (`ops/forgejo/bot.sh`, bot `paranoia-bot`), and a test install (`--test-modules`) also makes the fixture repositories of steps 12 and 13 (`ops/forgejo/acceptance-fixture.sh`); the owner journeys never pick the one of step 13 (their project makes its own repository through the GUI). Against another Forgejo, `REGISTER_URL` and `REGISTER_TOKEN_FILE` (the bot's token, read from the file, never printed) make step 4 register it through the page's form. Step 6's secret check passes when the picker offers no other project's and no managed token.

It uses no shell. A BLOCKED step does not stop the run; later steps go as far as they can. The BLOCKED reasons are the GUI gap list.

```
PW_CORE=/path/to/node_modules/playwright-core CHROMIUM=/path/to/chrome-headless-shell \
PASSWORD_FILE=~/owner.pw SKILLS_TOKEN_FILE=~/skills-fixture.token node ci/acceptance/first-run.js http://127.0.0.1:18410 out/
```

- `BASE` is the instance's URL (for a VM, an ssh tunnel to the guest's loopback AO). `OUTDIR` gets `results.json` and `stepN-*.png`.
- `PASSWORD_FILE` holds the owner's password (read, never printed). While there is no first-run screen (step 1 BLOCKED), the owner is made once on the target with `ao admin set-password owner` (password on stdin, `AO_DSN` from `/etc/ao_app/app.env`).
- `PROJECT`, `PREFIX`, `TEMPLATE` name the project it creates (default `acc1`, `ACC`, `software`); `DONE_WAIT_S` is how long step 9 waits (default 300).
- Install the VM with `ops/install.sh --test-modules` (M3 PR 3a): the deploy then installs the test modules, so step 9's Connector list offers the shipped `fake` connector
  (M0 gap 4), and the broker lists the provider modules `claude`, `openrouter` and `fake-provider` (which the project Connector list leaves out: a provider module serves no
  project). Without the flag, the one allowed shell step is `ops/install-connectors.sh --with-test-modules ""` as root, recorded as a gap.
- Steps 12 and 13's fixtures: a test install (`--test-modules`) with the bundled Forgejo runs `ops/forgejo/acceptance-fixture.sh`, which makes the Forgejo account `paranoia-bot` (kept when
  it is there), the private repository `paranoia-bot/acceptance-app` (step 13 picks it), the private repository `paranoia-bot/acceptance-skills` from `ci/acceptance/fixtures/skill-source/`, and a token that reads it in
  `/etc/ao_app/acceptance/skills-fixture.token` (root, 0600). Copy that file off the VM as you do the password and pass it as `SKILLS_TOKEN_FILE` (read, never printed); the
  step pastes it into a tool credential on the Credentials page. Without it step 12 is BLOCKED after the local source's check. Once the code host's bot (PR 5) is registered,
  the step can pick its credential instead.
- `INSTALL_RESULTS` (step 15): run the install as in step 4 (through `drop-keys.sh`, then `tee install.log`), then copy `grep '^RESULT ' install.log` off the VM (the RESULT lines
  hold no secret; the keys' block is never in the file). The M3 exit run fails without it.
- The test tool server of steps 6 and 11: a test install (`--test-modules`) starts `ao-testmcp.service`, `ci/fake/testmcp.py` on `127.0.0.1:8314` with the bearer `testtoken`
  (a public test value), and the install's RESULT line `test_tool_server=` says it answers `tools/list`. Readiness asks every granted server for its tools, so the slot `target`
  must hold a server that answers.
- It writes to the instance (a project and a card): run it on a throwaway VM, never on a live instance.

## Statuses and exit code
- `PASS`; `BLOCKED`: the GUI lacks the step (screen and what is missing: the gap list); `ERROR`: the script or a step it needs failed, so that step's record cannot be trusted (a renamed id, no project from step 5).
- Exit 0: the record is complete, BLOCKED steps included (the M0 deliverable). Exit 1: a step is ERROR. Exit 2: usage or browser. `STRICT=1` also exits 1 on any BLOCKED: the gate the M6 acceptance will use.
- `M3_EXIT=1` is the M3 exit run (design v3 §7, on a fresh product install with `--test-modules`): it exits 1 unless steps 3, 4, 7 and 10-15 PASS, so every integration
  (provider, code host, credentials, tool servers, skill source) was set up in the GUI only and travels in the config export, on an install that finished by itself.
- `M4_EXIT=1` is the M4 exit run (design v3 M4 §9, on a fresh product install with `--test-modules`, the release of the exit PR): it exits 1 unless the M3 steps and 6, 9 and 16
  PASS: a project whose environment was set up in the GUI only runs a card with the fake harness, and its run got what the page said. Step 1 stays BLOCKED until M6.
- Its red twin, `M4_RED_TWIN=1` with a project of its own (`PROJECT=acc2`) on the same VM after the exit run: the skill is taken off the form after the plan page was read and
  before the card starts, so the run's recorded plan differs from what the page said. It exits 0 only when it is seen red: steps 6 and 9 PASS and step 16 is BLOCKED on the
  skills (results.json `red_twin`); any other outcome exits 1.
- It refuses a live instance (port 8310 or 8443, or a tailnet name) unless `ACCEPTANCE_ALLOW_LIVE=1`: it creates projects and cards.

## The owner journeys (the release gate, release plan 2026-11-20)

`journeys/run.js` runs the four owner journeys in order on a fresh install, each step a GUI action as the owner does it, starting from the URL `install.sh` printed:
`j1-install-first-login.js` (one URL, the owner's account, a page that says what to do next), `j2-connect.js` (provider, code host, credential,
tool server, skill source: each Check green, and a broken one of each kind red in plain words, removed with a confirm), `j3-project.js` (a project from a template with its
workflow and agents, its environment, readiness green or a named fix with a link, the code host pick) and `j4-work.js` (a card to Done, the run's plan against what it got,
a failed run's reason with a link to the fix).

```
PW_CORE=... CHROMIUM=... PASSWORD_FILE=~/owner.pw SKILLS_TOKEN_FILE=~/skills-fixture.token INSTALL_RESULTS=~/install-results.txt \
  node ci/acceptance/journeys/run.js http://127.0.0.1:18410 out/
```

- Same rig and environment as `first-run.js` above (a fresh VM, `install.sh --access local --test-modules`, an ssh tunnel to the guest's 8310). `PROJECT` defaults to
  `jr1`, so `first-run.js` (`acc1`) can run on the same VM. `JOURNEYS=j2,j3` runs only those.
- Statuses: `PASS`; `FAIL` (the product lacks the step or gets it wrong: the reason is what the owner met); `BLOCKED` (a step it needs did not pass); `ERROR` (the script
  failed: fix the script). Exit 0 when the record is complete, 1 on an ERROR, 2 usage; `STRICT=1` also exits 1 on any FAIL or BLOCKED: the release gate.
- No SQL and no CLI shortcut inside a journey. The one CLI step is the rig's: while 1.3 has no first-run screen, the owner's password is set with `ao admin set-password`
  (the install's `RESULT first_run=` line says how); 1.3 stays FAIL and 1.4 says the account came from the CLI.
- A step that had to type a URL no page it saw links to lists it in `typed_urls`: the owner could not have clicked there.
- Bundle T2 (real run 4: three screen fixes that tests of rendered HTML passed and the real browser did not): `2.11` the setup list on the first page says Done for the skill source of 2.8 and the tool server of 2.6 and names them; `3.3b` picking another provider on an agent's Config page moves the Harness select to the harness made for its sign-in (htmx swap in the real page), Save, and the config page shows it, the agent put back as it was; `4.4a` the run page's Network refusals and Tool calls hold none of the client's own `server/discover` probes, and the card's Network line counts what the run page lists. The steps are `steps.js` `setupListCounts`, `harnessFollowsProvider`, `runRefusals`.

- `OUTDIR/results.json`: per journey and step the status, reason, screen, `screenshots` (the step's own at 1440 px and the UX shots of the pages it visited) and facts;
  `pages`: the UX record of every page visited.

### The rig's release (the runner checks it when it is given the install's output)

The journeys run on the release a real deploy makes, and a real release always carries proof: the box's own deploy builds it with `ops/release-build.sh --prove` (`ops/autodeploy.sh:7-9`,
`:82`, `:89`, and `ci/features/ops/harness-proof.sh:71` holds it there), and `ops/deploy.sh:86-93` installs each harness tree with `ao harness install --proof`, so the harness is proven only by
the release's proof. A release built without `--prove` ships `PROOFS.json` as `[]` (`ops/release-build.sh`, the `else echo '[]'` branch): every harness is installed `contract_ok=false`, the
agents' Harness list is empty and no card can run (run b, 2026-11-21: 3.3 and 4.3 red). `run.js` therefore refuses an install whose output (`INSTALL_OUTPUT`) shows no proven harness at all (exit 2, before any journey). One harness proven is enough: `--prove=fake` leaves `claude` and `pi` `contract_ok=false` and the run goes on, as the product's Harness list then holds `fake`. Without `INSTALL_OUTPUT` the check cannot run (journey 1.1 is then BLOCKED, so the verdict is not green).

1. **Build the release with proof**, on the build box, from the commit under test (the CI user `ao_ci` proves the trees; `pi` and `claude` need the CI stack up, `fake` only rootless podman):
   `HMS_REPO=<harness-memory-service checkout> BUILD_HOME=~/.cache/jrun-go HARNESS_PROVER='sudo -A -u ao_ci -H flock -o -w 300 /srv/ao_ci/ci.lock env PROVE_STACK_UP=1' SUDO_ASKPASS=<askpass script> ops/release-build.sh --prove <out dir> <commit>`
   The prover is a command line that `ops/release-build.sh:67` runs in front of `prove-release.sh`: `sudo -A` (a login that cannot `sudo -n`, as on the box, asks its askpass program), `flock -o -w 300 /srv/ao_ci/ci.lock` holds the CI lock (the file `ci/lock.sh` takes for the CI user; the proof must not overlap another CI run), and `env PROVE_STACK_UP=1` tells `ci/harness-proof/prove-release.sh:14,32` that the caller holds that lock, so it brings the CI stack up itself for `pi` and `claude`. A bare `sudo -n -u ao_ci -H` is `release-build.sh`'s default, right only where root or a passwordless sudo calls it (`ops/autodeploy.sh:89`), and proves `fake` alone.
   (`--prove=fake` proves only the harness the journeys run on). Its last lines must say `RESULT harness_trees=... proven=fake,...`; `proven=none` is the release the runner refuses (it reads the install's own harness lines, not this one).
2. **A fresh VM**: `<your VM tool> new jrN` (the rig's disk default is 40G: no minimum machine is documented, and the default build limit wants 20 GiB free, so run b's 15G VM failed the image build, 3.7).
3. **Receive it on the VM** as the install does (`docs/install.md` section 3): `{ cat paranoia-<commit>.meta release-recv.sh paranoia-<commit>.tar; } | <ssh to the VM jrN> sudo bash -s`.
4. **Install**: `<ssh to the VM jrN> 'sudo bash /usr/local/lib/paranoia/<commit>/ops/install.sh --access local --test-modules 2>&1' | ci/acceptance/drop-keys.sh | tee install.log`. The install prints the vault
   keys' block (`ops/install-keys.sh`) to the terminal it was started on, which here is this pipe (the install sets its own fd 3 to that terminal, so a redirect of fd 3 on the remote command does
   not reach it); `drop-keys.sh` takes the block out of the stream before `tee` writes the file, so the keys never reach a file on this host (a rig VM's keys are not needed afterwards).
   `INSTALL_OUTPUT` is `install.log`; `run.js` refuses a file that still holds the block (exit 2). `INSTALL_RESULTS` is its `RESULT` lines; copy the skills token off the VM (`SKILLS_TOKEN_FILE`).
5. **Tunnel and run**: `VM_SSH_OPTS="-N -L 18410:127.0.0.1:8310" <ssh to the VM jrN> &`, then `STRICT=1 node ci/acceptance/journeys/run.js http://127.0.0.1:18410 out/` with the variables above.
   No `RIG_CLI_OWNER` and no `PASSWORD_FILE`: step 1.3 makes the owner.

The steps they share with `first-run.js` are in `steps.js` (and `m4.js`); the browser, sign-in and page helpers in `lib/harness.js`.

### UX checks (`lib/ux.js`)

`ux.attach(page, {outDir, prefix})` returns `check(label, {again})`, run by the journeys on every page they open (once per path): horizontal overflow at 1440x900 and
390x844 (the page scrolls sideways; an element's content overflows its box with overflow visible; an element reaches past the right edge with no scrolling or clipping
ancestor), console errors and uncaught page errors, broken same-origin links (`a`, `link`, `img`, `script`: HEAD, then GET; 400 or more), and four full-page screenshots
(1440 and 390, light and dark through `prefers-color-scheme`). It knows no screen of the product, so any GUI script can adopt it.
