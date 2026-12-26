package render

import (
	"strings"

	"agent_orchestrator/pkg/contract"
)

const sourceNote = "Paranoia's own source is in /paranoia, read-only, at the commit the app runs. In a chat or a check, /work is the code of the project the turn is about (ready.md says which, or why it is empty), " +
	"read-only; it is Paranoia's source only when that project is Paranoia."

// placesText is ready.md's lines on the mode and the directories. A run with no card has the code of a project in /work, read-only whatever its mode says, not a checkout of its own.
func placesText(x *run, look *contract.Look, git string) string {
	var b strings.Builder
	cardless := look != nil && look.Work != ""
	switch {
	case x.Mode != "rw":
		b.WriteString("Mode: read-only. /work cannot be written and write tools of connected servers are refused; say so in your result if the task needs a write.\n")
	case cardless:
		b.WriteString("Mode: read-write. /work is read-only here; write tools of connected servers are allowed.\n")
	default:
		b.WriteString("Mode: read-write. You may change files in /work.\n")
	}
	b.WriteString(git)
	if cardless {
		b.WriteString(lookText(look))
		b.WriteString("Directories: /state is yours, survives between your turns and is the place to write. /outbox is where your answer and any evidence go (evidence under /outbox/evidence/).\n")
		return b.String()
	}
	b.WriteString("Directories: /work is your project checkout and working directory. /state is yours and survives between your runs on this card. /outbox is where your answer and any evidence go (evidence under /outbox/evidence/).\n")
	if look != nil {
		b.WriteString(lookText(look))
	}
	return b.String()
}

// lookDelta says what the source mounts hold in delta.md too: a resumed session reads that, not ready.md.
func lookDelta(inbox map[string][]byte, x *run, sp contract.WakeSpec) map[string][]byte {
	if sp.Look == nil || sp.Verb != "deliver" {
		return inbox
	}
	if d, ok := inbox["inbox/delta.md"]; ok {
		inbox["inbox/delta.md"] = append(d, "\n"+lookText(sp.Look)...)
	} else if x.CardID == 0 {
		inbox["inbox/delta.md"] = []byte("# Since your last turn\n\n" + lookText(sp.Look))
	}
	return inbox
}

// lookText is what the read-only source mounts hold.
func lookText(look *contract.Look) string {
	var b strings.Builder
	if look.Work != "" {
		b.WriteString(look.Words + " /work is read-only.\n")
	}
	if look.Paranoia != "" {
		b.WriteString("/paranoia holds Paranoia's own source, the release the app runs (commit " + look.ParanoiaCommit[:min(12, len(look.ParanoiaCommit))] + "), read-only.\n")
	}
	return b.String()
}
