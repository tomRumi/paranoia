package notes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/screen"
)

// screenWaits is how many waits in a row a note is asked at every pass, about five minutes. After that it is asked once per Pause, so after a long
// outage the notes follow within that time.
const screenWaits = 30

// askedScreen is what the last questions about a note gave. It is in memory only: after a restart every note is asked at once again.
type askedScreen struct {
	waits int
	at    time.Time
}

// words are the decoded strings of a note's arguments, which is what is screened: not the JSON around them, whose escapes could hide what a text says.
func words(v any, out *[]string) {
	switch x := v.(type) {
	case string:
		*out = append(*out, x)
	case []any:
		for _, e := range x {
			words(e, out)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			*out = append(*out, k)
			words(x[k], out)
		}
	}
}

// screenNew screens the notes not screened yet, the one asked longest ago first. The first one the screen could not be asked about ends it: each pass waits for one such call at most,
// and a note that alone never gets an answer holds up no other, as it is the last to be asked next time.
func (l *Loop) screenNew(ctx context.Context) error {
	ids, err := l.ids(ctx, `SELECT id FROM ao.proposals WHERE kind='note' AND status='queued' AND screen='' ORDER BY id`)
	if err != nil {
		return err
	}
	slices.SortStableFunc(ids, func(a, b int64) int { return l.screenAsked[a].at.Compare(l.screenAsked[b].at) })
	var errs []error
	for _, id := range ids {
		if a := l.screenAsked[id]; a.waits >= screenWaits && l.now().Sub(a.at) < l.Pause {
			continue
		}
		why, err := l.screenOne(ctx, id)
		errs = append(errs, err)
		if why != "" {
			errs = append(errs, l.screenWait(ctx, id, why))
			break
		}
	}
	return errors.Join(errs...)
}

// screenWait counts no try. The reason goes to every note not screened yet: the box in the chat and the owner's alert (pkg/ops) read it there.
func (l *Loop) screenWait(ctx context.Context, id int64, why string) error {
	if l.screenAsked == nil {
		l.screenAsked = map[int64]askedScreen{}
	}
	l.screenAsked[id] = askedScreen{l.screenAsked[id].waits + 1, l.now()}
	_, err := l.DB.Exec(ctx, `UPDATE ao.proposals SET waiting=$1 WHERE kind='note' AND status='queued' AND screen='' AND waiting<>$1`, why)
	return err
}

// screenOne screens one note. why is set when the screen could not be asked: the note waits as it is, unscreened and with no try counted.
func (l *Loop) screenOne(ctx context.Context, id int64) (why string, err error) {
	var raw []byte
	if err := l.DB.QueryRow(ctx, `SELECT args FROM ao.proposals WHERE id=$1`, id).Scan(&raw); errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	var args map[string]any
	if json.Unmarshal(raw, &args) != nil {
		_, err := l.DB.Exec(ctx, `UPDATE ao.proposals SET status='dropped', screen='unscreened', result='its arguments are no JSON object' WHERE id=$1 AND status='queued'`, id)
		return "", err
	}
	var text []string
	words(args, &text)
	a, err := l.Screen(ctx, strings.Join(text, "\n"))
	switch {
	case ctx.Err() != nil: // the app is stopping: this says nothing about the screen or the note
		return "", ctx.Err()
	case err != nil:
		return oneLine(err.Error()), nil
	case a.Outcome == screen.Off:
		_, err = l.DB.Exec(ctx, `UPDATE ao.proposals SET screen='off', waiting='' WHERE id=$1 AND status='queued'`, id)
	case a.Outcome == screen.Scored:
		_, err = l.DB.Exec(ctx, `UPDATE ao.proposals SET screen='clean', screen_score=$2, waiting='' WHERE id=$1 AND status='queued'`, id, a.Score)
	case a.Outcome == screen.Flagged:
		_, err = l.DB.Exec(ctx, `UPDATE ao.proposals SET status='dropped', screen='flagged', screen_score=$2, result=$3, waiting='' WHERE id=$1 AND status='queued'`,
			id, a.Score, fmt.Sprintf("clef marked it suspect (score %.2f)", a.Score))
	case a.Outcome == screen.Unscreened && a.Unscorable: // once more on the next pass, then it is dropped, never passed on
		_, err = l.DB.Exec(ctx, `UPDATE ao.proposals SET screen_tries=screen_tries+1, waiting='',
				status=CASE WHEN screen_tries+1>=$2 THEN 'dropped' ELSE status END, screen=CASE WHEN screen_tries+1>=$2 THEN 'unscreened' ELSE screen END,
				result=CASE WHEN screen_tries+1>=$2 THEN $3 ELSE result END WHERE id=$1 AND status='queued'`,
			id, tries, "clef could not screen it ("+oneLine(a.Reason)+"); see Settings, Deputy-owner")
	default:
		if why = oneLine(a.Reason); why == "" {
			why = "the screen gave no reason"
		}
		return why, nil
	}
	delete(l.screenAsked, id)
	return "", err
}
