package ops

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// ScreenWaits tells the owner, once, that memory notes have waited more than screenWaitAfter for the screen (PAR-245): one alert with the notes loop's reason
// (pkg/deputy/notes) and their number, closed when none waits that long. The notes are not dropped; they go on when the screen answers.
type ScreenWaits struct {
	Store Store
	Log   *log.Logger
}

const (
	ScreenWaitName  = "note_screen"
	screenWaitKey   = "notes.screen"
	screenWaitAfter = 5 * time.Minute
)

// Run looks every 30 s until ctx ends.
func (w ScreenWaits) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := w.Once(ctx, now); err != nil {
				w.Log.Printf("ops: the memory notes waiting for the screen: %v", err)
			}
		}
	}
}

// Once raises or closes the alert. A note's age counts from when it was written.
func (w ScreenWaits) Once(ctx context.Context, now time.Time) error {
	var n int
	var why string
	var oldest *time.Time
	if err := w.Store.DB.QueryRow(ctx, `SELECT count(*) FILTER (WHERE created_at<=$1), coalesce(max(waiting),''), min(created_at)
		FROM ao.proposals WHERE kind='note' AND status='queued' AND screen=''`, now.Add(-screenWaitAfter)).Scan(&n, &why, &oldest); err != nil {
		return err
	}
	if n == 0 || why == "" {
		return w.Store.Resolve(ctx, screenWaitKey)
	}
	notes := "1 memory note has"
	if n > 1 {
		notes = fmt.Sprintf("%d memory notes have", n)
	}
	where := " (Settings, Deputy-owner)"
	if strings.Contains(why, "Settings, Deputy-owner") {
		where = ""
	}
	text := fmt.Sprintf("%s waited more than 5 minutes for the screen: %s. Nothing is lost; they go on by themselves once the screen answers%s.", notes, strings.TrimSuffix(why, "."), where)
	return w.Store.RaiseAt(ctx, screenWaitKey, text, ScreenWaitName, oldest.Add(screenWaitAfter))
}
