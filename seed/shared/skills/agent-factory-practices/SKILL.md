---
name: agent-factory-practices
description: "Use when designing, reviewing or changing a multi-agent setup."
version: 0.1.0
license: MIT
platforms: [linux, macos]
---

# Agent factory practices

These are best practices for any setup where several agents work on tasks. The guide is harness-agnostic. It was distilled from Anthropic's `cwc-workshops` repository (Code with Claude 2026) and from building a multi-agent factory.

## How to use it

- **New setup:** go through the checklist below before the first real task. Each unchecked line is a design decision to make, not a nice-to-have.
- **Review of an existing setup:** score each line Have / Gap / Not applicable, citing the file or config. End with a sequenced plan (cheap fixes first).
- **Changing an agent's prompt, model or skill:** section 1 says how to know whether the change helped.

## 1. Measure, don't eyeball

- **Fast decision probes.** Build a fake task state (card history, inbox), send it to the real agent config (same prompt, skills, MCP and model), and score only the first action or protocol line. This takes seconds, not a full run. Run the probes on every prompt or model change.
- **Probes in both directions.** Every "should escalate / block / call the tool" probe has a twin that should not. A one-sided suite rewards always escalating, which floods the human.
- **A replay suite.** Use 3–5 real past tasks, graded by code where possible (check scripts) and by a per-criterion LLM judge otherwise. Store a baseline and report the change against it. Statuses are pass, fail and pass-slow, so cost counts without failing correctness.
- **Infra failures are not agent failures.** Rate limits, dead containers, failed readiness checks and export errors carry their own tag (for example `INFRA <kind>`). They must never look like an agent's own BLOCKED.
- **Keep full transcripts per run.** When a result surprises you, the transcript tells you whether it's the agent or the plumbing.
- **Record versions on every run.** That means the prompt version or hash, the skills commit, model, harness and image. Without them, a regression can't be pinned to a change.
- **Pick models per role on data.** Sweep the suites across models and effort levels; on a subscription, measure quota and time, not dollars.
- **Eval hygiene.** Tasks give the symptom, not the investigation (no hints). The grader rewards outcomes, not one fixed path. Check the grader on known-bad answers. Read some of the failures: they are often grader bugs.

## 2. Handoffs between agents

- **Typed results next to free text.** Each role also writes a small JSON result (verdict, evidence, ruled out, confidence). The orchestrator parses it strictly; malformed output means one retry, then escalation, never guessing.
- **Confidence drives escalation.** Below a threshold, or with no cited precedent, the decision goes to the human. This makes "never decide alone on X" auditable.
- **`Ruled out:` in every check.** List what was checked and found fine, and how. "Looks good" is not evidence.
- **Flag embedded instructions.** Content agents read (pages, files, other people's comments) is data. When some of it reads like instructions, the agent reports it with a marker, and the orchestrator alerts a human or ops. This is cheap prompt-injection telemetry, and it fits "protect by monitoring, not blocking".
- **Deterministic work belongs to the orchestrator.** Agents emit a block (decision, new card, children); the launcher or server does the action. This matches the Managed Agents `requires_action` pattern.

## 3. Defining done

- **The project goal outranks the task.** Every task is judged against the project's goals: who it's for, who maintains it, how it's handed over and how much documentation that needs. They differ per project, and **every project states them in the board's GUI**, visible to the owner and editable there. A project skill is optional; the goals are not. The orchestrator shows the goals first to every agent and refuses to start one on a project without goals. A site handed to a non-developer admin must expose everything in the admin UI and keep an admin guide. An internal tool may only need inline code comments.
- **The planner writes atomic acceptance criteria** (rows `A1`, `A2` … 3–6 of them, each its own row of the card, not a line of its text) for tasks big enough to refine. Each is one property that someone who didn't build it can check as pass or fail, and says how it is checked. Small fixes skip refinement and carry one or two; they are checked against what the task asks plus the project goals. Writing a full Definition of Done for them is overkill.
- **Checkers grade every criterion separately** (by its id, with its evidence), never with one overall score.
- **The reviewer is also the critic.** Besides "does it meet the acceptance criteria", it asks whether this is the right way to do it. It answers a fixed set of criteria, one line each (`ok` / `concern`), in a `Critique:` section:
  1. **project goal and Definition of Done first:** everything is judged against the project's goals (from the board's project settings) and the task's acceptance criteria when it has them; reaching the goal counts, not only passing the lines; anything that doesn't serve the goal is out of scope;
  2. **root cause, not a workaround:** when the work patches something an earlier change introduced, question that change's premise first and remove it if it should never have existed; a workaround fixing another workaround is a concern;
  3. project and factory guidelines followed, including the project skill's own checklist;
  4. existing tools researched before custom code (the platform's native features, installed extensions, existing components), naming what was checked;
  5. best practice for each area touched: frontend (reuse the design system, a new class only when nothing fits, WCAG 2.2 AA, responsive, semantic markup), backend (clear data model, validated input, no duplicated logic, no workaround stacked on a workaround, tests), infra (reproducible, configured not hand-edited, documented, reversible);
  6. consequences (where-used, what breaks, how to undo);
  7. security;
  8. efficiency (runtime, upkeep, agent cost);
  9. at least one alternative considered.

  A concern that makes the work wrong or unsafe means changes are needed. An owner-level choice becomes a decision. A good idea outside the task goes under `Follow-ups:` for the retro, without holding the task. To make this reviewable, the proposer states in its proposal what it checked first.
- **Cap the build ↔ review loop.** After N rounds, stop and hand the task to whoever fixes specs. A loop that doesn't converge means a bad spec, not a slow engineer.
- **QA is a bug hunt:** "Assume there are problems; find them." Render and inspect, fix, then verify again at least once. After a fix, re-test every line. An eval measured a real gain from this wording alone.
- **Invariants as code.** Each feature leaves a check script that the tester runs and the replay suite reuses. Keep the contract in the check, not as new markup in the product.

## Reusable agents, project-specific skills

- **One set of agents for every project of a kind** (for example every software project). Role prompts stay generic: no product, stack, design system or site name in them.
- **Project goals live in the board's GUI**, one long-text project setting per project (audience, maintainer, handover, documentation level). They are required.
- **Stack knowledge lives in the project's skill(s), when there are any.** The orchestrator mounts them per task from a project setting: the stack, the native features to try first, the design system and a **checklist** section. The reviewer and tester apply that checklist on top of the generic criteria. Without a skill, the generic criteria and the goals still apply.
- **Adding a project** = fill in its Project goals, plus its skills attribute and memory project (same name as the project) where needed. Writing a skill is optional, and the agents don't change.
- **Generic rules always apply**, whatever the stack: frontend (design-system reuse, WCAG, responsive), backend, infra, security, efficiency.
- **Review hook:** if a role prompt names a specific project or technology, move that text into the project skill.

## 4. Prompt size and composition

- Use the smell tests:
  - An input or tool output over ~2k tokens → give a script or a digest, not a dump.
  - "Always do X before Y" in a prompt → move it into a skill.
  - A subagent whose output is one number → it shouldn't be a subagent.
- Keep the system prompt short and put the knowledge in skills loaded on demand. The knowledge doesn't shrink; it moves out of the prompt until it's needed. (In the decomposition workshop, a 402-line prompt became 15 lines plus 400 lines of skills, and the score went from 71% to 92%.)
- **A tool with no nudge goes unused.** Name every tool's purpose in the prompt, and check in the transcripts that it gets called.
- **Tell agents what they already have.** Write an env inventory (skills, tools, credential names, access level) into the task inbox, so agents don't rediscover or rebuild things.
- Use one instructions file per harness (`CLAUDE.md` = `AGENTS.md`), so a harness change doesn't lose rules.

## 5. Memory

- **Separate curated team memory (read-only) from each agent's notebook (read-write).** Every note records which task and role wrote it.
- **Give one instruction per memory mount:** what to read, what to write and where. This is the main lever for memory quality.
- **Use entity-keyed notes** (`site/<page>: …`, `card/<id>: …`, `/companies/<TICKER>/<period>.md`), so a re-run updates or supersedes a note instead of piling up duplicates.
- **Seed a known-noise note** listing alerts and log lines that look alarming but aren't, so ops triage doesn't page on them. Keep a "things that burned us" gotcha list, ordered by frequency.
- **Consolidate in batches.** Periodically read recent transcripts and staged notes, write a *new* version, review the diff, swap it in and archive the old one. That is the Dreaming pattern; never edit in place without review.

## 6. Running it

- **Readiness is a hard stop:** skills, tools, logins and history are verified before an agent starts. A failure goes to ops, not to the owner.
- Run each task in its own environment, with egress limited to what the task needs and secrets only from a vault.
- Use a global concurrency cap across projects, plus rate-limit backoff.
- Scheduled jobs never wait on an interactive answer; they work from memory directly.
- Tag every resource with its task. Clean up only through one script with `--dry-run`.
- Take a restore point before any live change. Record who wrote what (attribution) instead of blocking access.
