package work

import (
	"strings"
	"testing"
)

// UX checklist: a long action shows progress, no dead end. A card that waits for the checks of its pull request says so in plain words on the card page, with a link to the pull
// request: the engine records the address in the card's state detail, the page shows "pull request 1" as the link, not the address.
func TestTheCardPageSaysWhatItWaitsForAndLinksThePullRequest(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "Merge me", "ready", "Waiting for the checks of http://127.0.0.1:3030/o/r/pulls/1 to pass. smoke.yml has not run yet", "", "")
	body := get(t, c, base+"/card/"+key)
	i := strings.Index(body, `id="step-line"`)
	if i < 0 {
		t.Fatalf("the card page has no step line:\n%s", body)
	}
	line := body[i:]
	line = line[:strings.Index(line, "</div>")]
	for _, want := range []string{`Waiting for the checks of <a class="link" href="http://127.0.0.1:3030/o/r/pulls/1" rel="noopener">pull request 1</a> to pass.`, "smoke.yml has not run yet"} {
		if !strings.Contains(line, want) {
			t.Errorf("the step line lacks %q: %s", want, line)
		}
	}
	if strings.Contains(strings.Replace(line, `href="http://127.0.0.1:3030/o/r/pulls/1"`, "", 1), "127.0.0.1") {
		t.Errorf("the step line shows the raw address: %s", line)
	}
	other, _ := waitCard(t, ctx, pool, "Plain wait", "ready", "Waiting for <b>a free slot</b>", "", "")
	if b := get(t, c, base+"/card/"+other); !strings.Contains(b, "Waiting for &lt;b&gt;a free slot&lt;/b&gt;") {
		t.Errorf("a state detail without an address is shown as escaped text")
	}
}

// The board card says "pull request N" too, never the address (cut mid-address it reads as a broken link): one helper, the card page's own.
func TestTheBoardCardNamesThePullRequestNotItsAddress(t *testing.T) {
	ctx, pool, c, base := waitsWorld(t)
	key, _ := waitCard(t, ctx, pool, "Merge me", "ready", "Waiting for the checks of http://127.0.0.1:3030/o/r/pulls/1 to pass. smoke.yml has not run yet", "", "")
	board := get(t, c, base+"/board/demo")
	i := strings.Index(board, `data-card="`+key+`"`)
	if i < 0 {
		t.Fatalf("the board lacks %s", key)
	}
	card := board[i:]
	card = card[:strings.Index(card, "</article>")]
	if !strings.Contains(card, "Waiting for the checks of pull request 1 to pass.") || strings.Contains(card, "127.0.0.1") {
		t.Errorf("the board card does not name the pull request in words: %s", card)
	}
}
