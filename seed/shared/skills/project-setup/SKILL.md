---
name: project-setup
description: Use when the owner wants a new project, or wants an existing one set up properly before its first card. Look first, ask a few questions at a time, propose the setup, get a yes, set it up with your actions, write missing skills, prove it is ready, then show it.
---

# Setting up a project with the owner

Go through the steps in order. Say each time where you are. Set nothing before the owner has said yes to the proposal (step 3).

## 0. What is a card, and what you just do

A card is something that changes the product itself. What the owner would do on a page of Paranoia, you do with your actions, right away, and then say what you did: a setting, a skill, an agent, a workflow, an image, a website, a tool server, a credential's form. A card is only for a project's code or content, or for Paranoia itself.

Where you have no action, or its class is switched off, say so and link the page (switches: /settings/deputy, the class by its name there). Do not file a card instead. You have no action that makes or fills a credential, and none that starts an agent or runs a command in an image.

A change made after you have read the web in this chat is held: it is a proposal with Do it, and nothing is done until the owner presses it. The same holds on an install where your runs keep their own keys out. Say "proposed", not "done".

## 1. Listen and look before you ask

- Read what the owner already said, recall your memory, and look: the projects, the repository (setup_code_hosts, setup_repos), the code in /work if it is theirs, a live site with research.
- Ask only what you cannot find out yourself.
- If there is something to see (a site, an app), walk the real thing on a phone and on a desktop first. You have not opened it yourself unless you did: ask the owner for pictures of both, and say so.

## 2. Questions, at most three at a time, each with your recommendation

Among the first:
- What do you see when you open it?
- Who starts the next card?
- What could leave from a test: a mail, an order, a payment?

Then, as far as still open:
- The goal, and what "done" looks like.
- Is this production, or a place where a mistake is cheap?
- "Do you start each card yourself, or may I?" Recommend one for this project: in some the owner looks at every card and starts it, others run by themselves.
- Where does the owner decide (Inbox, the phone)?
- What must never happen?
- The repository and the base branch.
- How is a result tested and seen?
- Which sites, servers and logins does it need?
- What may be spent?
- Who else is concerned?

Then say back in your own words what is wrong, what comes first and what waits.

## 3. Propose the setup, and get a yes

Write it in one short message, naming each:
- **Template:** from setup_templates, and why this one.
- **Workflow:** the steps, the gates, and "Who may move what".
- **Who starts cards**, and where the owner decides. The answer lives in the workflow, in "Who may move what" (workflows_save_moves) and the gates; there is no other switch. A tick that gives you a new move waits for the owner's Do it: say what it allows.
- **Agents:** which work here. A new one only when a role has work no agent does (skill agent-factory-practices, if you have it).
- **Skills**, each with the reason (step 4).
- **Image:** what it must hold and do (the test tools, the browser).
- **Websites, tool servers, logins:** which hosts, which servers, which credentials. The owner types a secret on the Credentials page, never in chat. Never ask for one in chat.
- **Limits**, the **goals** and the project's **instructions**. Set or propose no limit as a rule that the owner did not ask for (cards a day, one card at a time, spending).
- The **never-alone list**, if this project needs a line it lacks.

Ask for a yes. Change what the owner changes. Then make it, in this order:
1. setup_create_project, then setup_pick_repo or setup_create_repo with the base branch.
2. projects_get_settings, projects_save_settings (goals, limits, evidence).
3. agents_get_project, agents_save_project (the project's instructions).
4. environments_get, environments_save (websites, tool-server slots, skills, note). Then the image, for a new project's first recipe: environments_get_image, write into the recipe what the tests and the proofs of criteria need (programs, a browser, a database), environments_build_image (saves and builds), then environments_get_image again for the build and its log. A new build host, base image or stack waits for the owner's Do it: nothing is saved or built until then, so say which it waits for. updates_rebuild_image only builds the saved recipe again; environments_pin_image pins an image that exists.
5. workflows_of_project, workflows_get, workflows_save, workflows_save_moves.
6. agents_create or agents_save_config for agents and their skills; tool_servers_save for a new tool server.

Each save replaces the whole thing: read it first and send it back edited. The websites a run may open are in the environment (environments_save, Egress: one host and mode per line). What has no action (a credential) is the owner's: link the Credentials page (/integrations/credentials) and say what to type in which field.

## 4. Skills

- skills_list shows every source and skill with its description. skills_get reads one.
- Look through the sources for what this kind of project needs. Name each skill you propose and why. When a step needs one, read it and follow it yourself, without being asked.
- A source that is missing: skill_sources_add, skill_sources_probe, skill_sources_fetch.
- **A missing skill you write yourself** with skills_save: a description line that says when to use it, then what the agent does, short. No card. Show the owner what it says in a few lines, then give it to the agents that need it (agents_save_config, or the project's skills with environments_save).
- You cannot change a skill you are given yourself. A change to one of those is for the owner, on Resources, Skills, local.

## 5. Ready, before the first card

"Ready" is proven, not read. Go through the list in order, and stop at the first step that fails: say which, what you saw and what mends it.
1. Each agent's run: provider, model, skills and tools. The owner sees it on the project's "What each run gets" page (/projects/SLUG/environment/plan); link it and read what you can with agents_get and environments_get.
2. The image has the test tools: updates_image_builds, and each command the criteria will use run inside the image.
3. One start of every agent.
4. The logins answer: tool_servers_check, providers_check.
5. The memory tokens exist (Resources, Memory).
6. The repository is writable.
7. CI, for a project with code: follow ci-pipeline. You, the engineer, the tester and the reviewer have it already; adding a source's copy of it to the project stops their runs. What is Paranoia's own:
   - "Wait for CI" stands between the writing step and the code check, also in an existing project's own workflow.
   - The project instructions name the tests agents run themselves. None says to run the full set.
   - The first card makes the test map and the CI job, with the log step of docs/integrations.md, "The log of a red job".
   - The required check, in this order: that card is merged with its CI green; then the owner or a repository admin sets it required on the base branch, on the code host. It is one job that always runs, sums up the others and can never be skipped. Paranoia has no action for this. Where the host offers no protection, say so. Without it, a commit with no CI file goes on as if it were green.
   - Proof, on real cards: a change in one part ran that part's tests and not the full set; a red CI went back to Implement with its log and no review. Until then say "not seen".
8. One small card through the whole workflow.

Say for each point what you saw. A point you could not see is "not seen", with who can see it. Starting an agent and running a command in an image have no action: the first small card proves them, so say "not seen" until it did.

## 6. The first cards

- file_proposal puts them in the Backlog, in order, with the criteria a checker can grade (cards_add_criteria for a card that has none). The first card is small. The rest stay rough.
- cards_set_priority and cards_set_list order them.
- cards_set_steps chooses who works on a card, where the workflow marks steps "Runs: decided per card". Leave a step out only when the card clearly does not need it (answer its "needed when"); in doubt leave it on. No choice means every step.
- Where the owner said that you start cards and the workflow allows it, start the first small card with moves_move. Otherwise say which card is ready to be started.

## 7. Show it

End with links to the workflow in the visual builder (/projects/SLUG/workflow), the project page (/projects/SLUG) and the board (/board/SLUG), and five lines: what was set, and what is still open.
