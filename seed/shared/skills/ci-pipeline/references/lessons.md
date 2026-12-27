# What the rules cost before they were rules

From real software projects run by agents, November and December 2026.

| What happened | What it cost | Rule |
|---|---|---|
| Agents ran a project's full test because the instruction said so: maker, maker again, tester, on nearly the same code | 3 x 53 minutes on one card | the pipeline picks, once per commit |
| One CI ran the same short set for a text and for code that handles money | faults only the full set can see were left to an agent's memory | the map |
| 39 runs of December that were not green, sorted by cause | 954 minutes: product 35 %, test or rig 29 %, machine 17 %, hygiene 16 %, unknown 2 % | sort a red run first |
| The same missing file permission was pushed three times | 104 minutes | hygiene first, and runnable in dev |
| Five runs repeated a fault that the log of the run before had already shown | 128 minutes | red goes back with its log |
| The account that should read the log had no right to read it; the maker got "checks are red" and guessed | not noticed until somebody looked for the cause | break a test on purpose and look |
| A project's workflow posted no log although the rule said "red goes back with its reason": the template had it as a remark, not as a step | two more starts of the maker without the reason, on one card | the template holds the step |
| One test certificate expired | 4 runs, 110 minutes, and everything red until it was found | tests make their own certificates |
| Timing tests on a busy machine, for example 4.09 s against a limit of 4 s | 6 runs, 171 minutes | no races with the clock |
| The chain stopped at the first red suite | several release runs in a row, up to 70 minutes each, for faults that one run could have shown | show every red at once |
| Ten checks that break a rule on purpose no longer matched the code. Three of them ran only at night, and the night run had been off for four weeks | found by chance, 70 minutes into a release run | nothing only at night; a one-second check that they still fit |
| All tests green on an 8-core server. On a fresh 2-core machine the application started and answered nothing: background listeners had taken all four database connections | would have hit every small install | release test on the smallest supported machine |
| Green in all user journeys, but only with stand-ins for the outside services | the first real run failed at once | once per release with the real services |
| A change was merged on "all green" from the maker; one check had run before the last commit | the main branch stayed red for hours | a result belongs to a commit |
| A test helper used an administrator's key; the installed product has fewer rights | a missing right was seen only in use | test with the installer's rights |
| Every test built its database from nothing; two packages ran their tests one after the other | card check of 11 to 13 minutes; measured with a copied database and tests side by side: 309 instead of 548 seconds for those two | section 6 |
| Two jobs on one runner would have shared a network in which `postgres` meant both databases | noticed before it was switched on | a network per job |
| A card that deletes the CI file would pass "Wait for CI" as if it were green when the base branch requires no check | found by reading, before it happened | the base branch requires the check |
