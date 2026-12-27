package contract

import "time"

// RunCheckTool is the factory tool that has Paranoia run a command in the calling run's container and record how it ended (ao.run_checks, pkg/runcheck).
const RunCheckTool = "run_check"

// DecideNotesTool is the one tool of a run that decides memory notes (pkg/deputy/notes; the server is deputy_tools).
const DecideNotesTool = "decide_notes"

// CurateNoteTool and SubmitPagesTool: the one tool of a memory curation run that decides new notes, and of one that merges verified notes (pkg/deputy/curate).
const (
	CurateNoteTool  = "curate_note"
	SubmitPagesTool = "submit_memory_pages"
)

// RunCheckNotify is the channel the broker notifies when it wrote a command for the app to start.
const RunCheckNotify = "ao_run_check"

// The states of ao.run_checks. Only done has an exit code, and only done with exit code 0 counts as a look.
const (
	RunCheckAsked      = "asked"
	RunCheckRunning    = "running"
	RunCheckDone       = "done"
	RunCheckUnfinished = "unfinished"
)

// RunCheckTake is how old a command may be when the app still starts it. The broker waits longer than this for the start, so one it gave up on is never started late.
const RunCheckTake = 30 * time.Second

// RunCheckCommandMax bounds the command, in characters.
const RunCheckCommandMax = 4000
