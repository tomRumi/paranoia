package memory

import (
	"regexp"
	"strings"
)

// The recall a run is handed at its start, in the shape `hms recall -format=context` prints (harness-memory cmd/harness-memory/cmd_recall.go:122-179, internal/server/server.go:612-630 ContextBlock):
// the query is the card's text cut to 400 runes, the answer keeps only real hits (no empty-state lines), is cut to 2500 runes, and is wrapped in one memory-context block (square brackets in
// ready.md, see briefBlock). Nothing at all when there is nothing to add.
const (
	ContextQuery  = 400
	ContextBudget = 2500
)

var noiseLine = regexp.MustCompile(`^\[(global )?(wiki|memory|fact)(:| unavailable)`) // server.go:610

// RecallQuery is what a run's start asks memory: the card's title and description (a chat turn: the owner's newest message, as the broker passes it), cut like hms cuts a hook's prompt.
func RecallQuery(title, body string) string {
	q := strings.TrimSpace(strings.TrimSpace(title) + "\n" + strings.TrimSpace(body))
	if r := []rune(q); len(r) > ContextQuery {
		q = string(r[:ContextQuery])
	}
	return q
}

// plain neutralises what a recalled text could use to steer or break the brief: it was written by another agent and nobody has verified it. Angle brackets become single guillemets (ready.md
// carries no angle-bracket tag: a provider answers 403 to them), and the marker of this block, opening or closing, is turned into words.
var plain = strings.NewReplacer("<", "‹", ">", "›", "[/memory-context", "(/memory-context", "[memory-context", "(memory-context").Replace

// keptLines are the real hits of an answer, cut to the budget, made plain and quoted one by one ("| "): no line of a note can be the block's own closing line or look like the brief's text.
func keptLines(answer string) []string {
	if r := []rune(answer); len(r) > ContextBudget {
		answer = string(r[:ContextBudget]) + "…"
	}
	var keep []string
	for _, l := range strings.Split(answer, "\n") {
		if strings.TrimSpace(l) != "" && !noiseLine.MatchString(l) {
			keep = append(keep, "| "+plain(l))
		}
	}
	return keep
}

const blockHead = `memory-context source="harness-memory-service" note="recalled automatically from earlier work; check it before relying on it"`

// briefBlock turns the text of a recall answer into the block the starting brief (ready.md) carries: the real hits of `hms recall -format=context`, the wrapper in square brackets. "" when the
// answer holds no hit.
func briefBlock(answer string) string {
	keep := keptLines(answer)
	if len(keep) == 0 {
		return ""
	}
	return "[" + blockHead + "]\n" + strings.Join(keep, "\n") + "\n[/memory-context]"
}

// Recalled is what one memory server answered at the start of a run: its text, or the reason it did not.
type Recalled struct {
	Server string
	Text   string
	Err    string
}

// Recall statuses, as runs.recall_status holds them.
const (
	RecallOK          = "ok"          // at least one server gave hits
	RecallEmpty       = "empty"       // every server answered and none had a hit
	RecallUnavailable = "unavailable" // no server answered
)

// Brief builds what the run's ready.md carries from the answers: the status, and the text (one block per server that had hits, each under the server's name; the reason for each that did not
// answer). The run is never held back by a failure: it is told memory was unavailable and to call recall itself.
func Brief(answers []Recalled) (status, text string) {
	var b strings.Builder
	got, failed := 0, 0
	for _, a := range answers {
		switch {
		case a.Err != "":
			failed++
			b.WriteString("Memory server " + a.Server + " did not answer at the start (" + plain(a.Err) + "); call recall on it yourself.\n")
		default:
			if blk := briefBlock(a.Text); blk != "" {
				got++
				b.WriteString("Recalled from " + a.Server + " at the start of this run:\n" + blk + "\n")
			}
		}
	}
	switch {
	case got > 0:
		return RecallOK, b.String()
	case failed == len(answers) && failed > 0:
		return RecallUnavailable, b.String()
	}
	return RecallEmpty, b.String()
}
