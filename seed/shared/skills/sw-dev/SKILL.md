---
name: sw-dev
description: "Use when fixing bugs or test findings or reviewing much-patched code: weigh worth first, fix the cause, keep code integrity and the end goal in view; no patchwork, no edge-case chasing."
---

# Software development: fix what's worth it, keep the whole in view

Two failures this prevents:
- **Patchwork.** Each finding gets its own hyperspecific fix. Each fix adds a condition and brings the next bug. Tests stay green, so tests won't catch it.
- **The rabbit hole.** Time goes to the edge case of an edge case while the goal waits.

A project's own skill and rules win where they are stricter.

## 0. Name the end goal
Write in one or two lines what the product must do for its user, and what must always be true. Judge every finding and every fix against it. If you can't connect a piece of work to it, stop and ask why you are doing it.

## 1. Weigh first
Before fixing anything, sort the findings. Don't start on the first one in the list.

**Always fix.** Failures that break the product's core promise or can't be undone. Define these per project, up front, as a short list. Typical: data lost or corrupted, a security or permission check bypassed, work done twice with outside effects, something stuck with no visible reason, the product reporting something untrue.

**Everything else:** rate it.
- **Likelihood:** does it happen in normal use, under ordinary faults, or only when several rare things line up? Say how you know. Observed beats imagined.
- **Harm:** what does the user lose? Can they see it and recover?
- **Cost:** the size of the fix, plus what it risks and what must be re-proven after it (a long test run counts).

Fix it when harm times likelihood clearly beats cost. If not, write one line in a known-risks list (what, likelihood, harm, why not now, when to look again) and move on. A risk written down is a decision; a risk chased is time; a risk ignored is neither.

Weighing changes what you fix, never what you check. Don't loosen a check or a test to get past a finding. A test failing once is a bug until shown otherwise; then weigh it. Don't polish a list down to zero: stop when the risk stops falling.

## 2. Fix at the level of the cause
**Removing the root cause comes before fixing the issue.** Before you apply any fix, ask: is this fix needed at all? Would a cleanup, removing what made the issue possible, be the better answer? Example: the seed re-created deleted projects on every deploy. The fix was not an exception for deleted slugs but taking the demo projects out of the product seed.

For each fix worth doing, write this first, and put it in the commit message:
- **Cause:** why the design allowed it, not where it showed up.
- **Class:** what else can fail the same way. Search for it. Fix the neighbours or list them.
- **Level:** the highest one that removes the cause. In order: remove code; change a rule or who owns what; a local fix. A local fix says why nothing higher fits.
- **Test:** seen red first, and it fails for the right reason.

A fix that only adds a condition or a special case for one scenario is a patch. It needs a stated reason. If the fix patches an earlier fix, question that fix's premise first; remove it if it should never have existed.

## 3. Repeats are a signal
Stop patching and look at the shape when:
- a function or file has taken 3 or more fix commits in a round;
- the same class of bug comes back a second time;
- a function past about 80 lines, or a file past about 600, is still growing;
- one rule is stated in two places (states, permissions, retries, limits).

Then restructure it, or write down why the shape is right. These are triggers to look, not targets to game. Automate them where a project is long-lived: a small script over `git log` and the source, run per release or milestone.

## 4. Read the whole code, not just the diff
Diff reviews miss patchwork. After a few fix rounds and at each milestone, someone who didn't write it reads the affected code from top to bottom as a new reader, **without the findings list or the fix history**, and answers:
- Could a new builder hold this in their head? Where not, what's the simple version?
- Where does it look patched: conditions for one scenario, repeated checks, state tracked twice, order that only works by luck, behaviour only history can explain?
- Is each rule in one place? Does the code match the design?
- What would you remove? What should be left alone?

Output: a short list ranked by what most lowers future bugs, each rated for likelihood and harm, with a rough size. Those findings go through section 1 like any other. Keep attack reviews too; they find different things.

## 5. Consolidate
After a fix round, before the next feature: one pass that removes what the fixes made redundant and merges special cases into one rule. No behaviour change and no new features in that pass, with the tests unchanged and green, and with mutation or fault tests re-run if the project has them. Net non-test lines should fall. Report the number.

## 5b. Running it with sub-agents
Write the end goal and always-fix list to a file first and give its path to every reviewer and builder. Order: attack review, weigh, cause-level fix round (commit messages carry Cause/Class/Level/Test), new-reader review (brief forbids reading history, findings and regression tests), consolidation pass, focused confirmation review. Run the new-reader review in parallel with the attack review; weigh both together since they touch the same code. A sub-agent's report is a claim: re-run format, vet and the full suite yourself.

## 6. Check you're still on the goal
At each stop, ask:
- Which finding am I on, and how does it connect to the goal?
- Has the list been growing for a while, with the goal no closer? Say so and re-weigh.
- Is the fix now bigger than the risk it removes?
- Am I building test tooling, or fixing the test instead of the product? Fine if it buys real proof. Otherwise stop.

Report plainly what was fixed, what was accepted and why, and what isn't proven.
