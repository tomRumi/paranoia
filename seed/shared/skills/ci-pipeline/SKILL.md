---
name: ci-pipeline
description: "Use when setting up, changing or judging how a project is tested: a CI job, which tests run for which change, a test environment for QA, a slow, red or flaky pipeline, or a new software project's first card. Holds the stages from dev to production, the rule that the pipeline and not the agent picks the tests, a small change-to-tests map with a ready script, and the mistakes already paid for."
---

# CI pipeline: the change decides which tests run

**The rule.** The pipeline picks the tests from the files that changed. It runs them once per commit and stops the card when one is red. No agent decides what needs testing, and no sentence in an instruction stands in for a gate.

Agents do what a pipeline cannot: use the result like a customer, judge the acceptance criteria, try to break it.

Works for any language. A project's own skill wins where it is stricter.

## 1. The stages

| Stage | Where | What runs | Who acts on red |
|---|---|---|---|
| Dev | the maker's own container | the smoke command (one short, fixed set), and the test the maker is writing | the maker |
| Card check | CI, on the card's branch, **before the code review** | hygiene checks, then the suites the map picks | back to the maker, with the log; no review is spent |
| QA | the product started from **exactly this commit**, with its own data | the tester as customer and as admin, each acceptance criterion, attempts to break it | back to the maker |
| Release | CI, on the merged code | the full set | not released |
| Production | the live system | a health check against a baseline taken before; a tried way back | go back first, then look |

**QA before the merge** happens in the tester's own container: the product is started there at the card's commit. Two cards then never disturb each other's data. A shared test address that always holds the latest merged state is for the owner to look at, and for browser tests after the merge. Neither ever holds production's data or keys.

**A product that others install** has one stage more before a release: a fresh machine of the smallest supported size, the installation, the users' main journeys, and once the real outside services instead of stand-ins.

## 2. The map

One file in the repository: folders to suites. `templates/test-map.json` is a start, `templates/select.py` reads it (Python 3.8, no packages; the test image needs `python3`, which many Node and Go images lack).

- **A file nobody listed runs everything.** Then a forgotten entry costs time, never safety.
- The map, the pipeline itself, lock files and the framework's version run everything.
- Text only runs the hygiene checks.
- An entry ending in `/` is a folder, any other entry is one file.
- A suite covers a feature the user knows ("ordering", "payment"), not a folder of tests.
- When a module changes, the quick tests of what **uses** it run as well. Its slow proofs run only when the module itself changes.
- `select.py --check` runs in the CI: every entry names something that exists, every suite exists and is used. It lists the files nobody named.
- The maker, the CI and the release use this one map. There is no second list. `select.py` also counts files that are not committed yet, so the maker sees the same choice.

## 3. Rules for the run

1. **The base branch requires the check** (branch protection). Without that, a card that deletes the CI file passes as if it were green.
2. **A change to the map, the CI or a check is reviewed as such:** it can weaken its own gate. The reviewer compares what ran before and after.
3. **Cheapest first.** Format, types, secrets, generated files: seconds. Then unit tests, then browsers and slow proofs.
4. **Show every red of a stage at once.** Stopping at the first one costs a full round for each fault.
5. **A result belongs to a commit.** Merge only the commit that was tested, and only when it is not behind the main branch. Tell reviewer and tester which run was green, so they do not repeat it.
6. **Red goes back with its reason:** job, link and the end of the log. Some code hosts give an agent no log unless the job posts it, and the account that reads it needs the right to. Try it once.
7. **A test that did not run is not a pass.** Print it by name with the reason. A missing database or browser fails the run.
8. **Pin what runs:** images by digest, tools by version, packages from a lock file or a local copy. No download from the open internet inside a test.
9. **No secret in a log, an argument or a test's data.** Scan before anything is published.
10. **Test with the rights the product really has,** not with an administrator's.
11. **Everything a run makes is gone afterwards,** also when it was killed: containers, databases, ports, files.
12. **The time limit of the job is longer than the full set takes,** because an unlisted file runs all of it.

## 4. A red run

Sort it before touching anything:

- **The product is wrong:** fix the product.
- **The test or its rig is wrong:** fix it once, for all tests of its kind (one helper, one fixture). If it comes back, simplify or delete it, and say so.
- **The machine was:** full disk, too little memory, a second run beside it. Fix the machine, then run again.

Never run again and hope. Never loosen a check to get past it. The second red of the same test is a reason to look at its whole class.

## 5. Tests that stay honest

- **No races with the clock.** Use a fake clock, or wait for the event. Where real time is needed, keep the limit several times above what a busy machine takes, and still below what the fault would take.
- **A gate is trusted only after it was seen red.** Plant one fault for each new gate, see it caught, take it out. Do it again when the code it guards has moved.
- **Nothing runs only at night unless somebody reads it.** A nightly run that is switched off rots unseen. Either it blocks something or it goes.
- **Few strong tests beat many brittle ones.** No pixel comparisons, no exact wording where the wording does not matter.

## 6. When the card check takes more than 10 minutes

Measure first: time per suite and per package, waiting for a runner included. Then, in this order:

1. Remove what runs twice: the same tests on the same commit, by agent and by CI.
2. Give every test its own database, copied from one that was migrated once, on a throwaway server that does not wait for the disk.
3. Run the tests of slow packages side by side: no fixed ports, no shared names or rows. Split the one test that takes minutes.
4. Share a build cache that jobs read and cannot change.
5. Cancel the older run when a newer commit arrives on the same branch.
6. Only then a second runner, with a network of its own for each job.

The full set runs before a release, not once per card and agent.

## 7. A new project, before its first card

- [ ] The map: "everything" for all paths at first, one entry more with each suite that comes
- [ ] One CI job that runs `select.py` and then the suites, on every card branch (`templates/ci.yml`; its first lines say what to set)
- [ ] The base branch requires that job
- [ ] The step "Wait for CI" in the workflow, before the code review, with its way back to the maker
- [ ] One smoke command for makers, under two minutes
- [ ] The end of a red log reaches the maker: break a test on purpose and look. That is also the first planted fault
- [ ] The project's instructions in one line: "Makers run the smoke command; the CI runs what the map picks; testers use the product"

## 8. Signs that it has gone wrong

- An instruction says which tests an agent has to run before a merge.
- The full set runs more than once on nearly the same code.
- "Just run it again" is said twice in a week.
- Nobody can say how long the check takes, or what it left out.
- The pipeline is green and the first real user finds the product dead. Then a stage is missing.

What each rule cost before it was one: `references/lessons.md`. Read it before you argue a rule away.
