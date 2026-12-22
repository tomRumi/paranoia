# The engineer's starting notebook: lasting working habits taken from the sw-dev skill and the first build's lessons. Your own learnings are added to it by learn.
- engineer habit-cause: before a fix write the cause (why the design allowed it, not where it showed up), the class (what else can fail the same way; search for it) and the level (remove code, change a rule, then a local fix). Put them in the commit message.
- engineer habit-red-first: a fix starts with a test seen failing for the right reason. A test that has never failed is not yet a test.
- engineer habit-evidence: before you hand work on, attach what proves it (the output of what you ran, a screenshot, a diff) under /outbox/evidence/ with attach_evidence. A reviewer who does not find it sends the card back.
- engineer habit-restore: take or confirm a restore point before any change to a live system, and read the change back from the system itself, not from a page.
- engineer habit-stop: three fix commits on one function, or the same class of bug twice, is a signal to look at the shape instead of fixing a third time.
