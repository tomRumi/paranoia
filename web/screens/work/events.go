package work

import (
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/naive"
	"agent_orchestrator/web/core"
)

// sseWrite sends one event. A multi-line payload is sent as several data lines (the browser joins them with newlines).
func sseWrite(wr http.ResponseWriter, id string, data string) {
	if id != "" {
		fmt.Fprintf(wr, "id: %s\n", id)
	}
	for _, l := range strings.Split(strings.ReplaceAll(data, "\r", ""), "\n") {
		fmt.Fprintf(wr, "data: %s\n", l)
	}
	fmt.Fprint(wr, "\n")
	wr.(http.Flusher).Flush()
}

// changes is a stream's step for one drawn block: sent when its fingerprint moves, not on the first look (the page was rendered with that state).
func changes(wr http.ResponseWriter, fingerprint func() (string, error), draw func() (template.HTML, error)) func() bool {
	last := ""
	return func() bool {
		fp, err := fingerprint()
		if err != nil || fp == last {
			return err == nil
		}
		first := last == ""
		last = fp
		if first {
			return true
		}
		h, err := draw()
		if err != nil {
			return false
		}
		sseWrite(wr, "", string(h))
		return true
	}
}

// events is the live channel. Four kinds, all authenticated, all unnamed events (the htmx 4 swap rule):
//
//	?board=<slug>      the whole column set whenever any card of the project changed (state events: a new connection starts with the current state, nothing can be lost)
//	?card=<KEY>&since  one activity row per history row after the last id the client saw (Last-Event-ID wins over since): a reconnect replays what it missed, once
//	?cardpanel=<KEY>   the card's side panel whenever it changed, or the fingerprint of a SlotCardSide section did
//	?waits=<KEY>       the panes at the top of the card page, only when what waits changed (typed words are not wiped by other changes)
//	?inbox=1           the inbox rows whenever they changed
func (w *W) events(wr http.ResponseWriter, r *http.Request, u *core.User) {
	if _, ok := wr.(http.Flusher); !ok {
		http.Error(wr, "no streaming", 500)
		return
	}
	q := r.URL.Query()
	h := wr.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	fmt.Fprint(wr, "retry: 2000\n\n")
	wr.(http.Flusher).Flush()
	ctx := r.Context()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	last := ""
	var lastID int64
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		lastID, _ = strconv.ParseInt(v, 10, 64)
	}
	if s := q.Get("since"); s != "" {
		if n, _ := strconv.ParseInt(s, 10, 64); n > lastID {
			lastID = n
		}
	}
	step := func() bool { return true }
	switch {
	case q.Get("board") != "":
		p, ok := w.project(r, q.Get("board"))
		if !ok {
			return
		}
		step = func() bool {
			var fp string
			if err := w.DB.QueryRow(ctx, `SELECT md5(coalesce(string_agg(id||':'||state||':'||state_detail||':'||stage_key||':'||priority||':'||backlog_list||':'||title||coalesce(step_choice::text,''), ',' ORDER BY id),'')
				||'|'||(SELECT coalesce(string_agg(i.id::text, ',' ORDER BY i.id),'') FROM ao.inbox_items i WHERE `+core.OwnerOpenSQL+`)||'|'||`+boardTagsPrint+`||`+boardWaitsPrint+`) FROM ao.cards WHERE project_id=$1`, p.ID).Scan(&fp); err != nil {
				return false
			}
			if fp == last {
				return true
			}
			last = fp
			vm, err := w.boardData(r, u, p, q.Get("scope"))
			if err != nil {
				return false
			}
			vm.OOB, vm.Tags.OOB = true, true // the pills, the tag row and the strip live outside #board: they ride along as out-of-band swaps, so a decision that appears or goes is shown without a reload
			payload := string(w.render("cols", vm.Cols) + w.render("pills", vm) + w.render("tagrow", vm) + w.render("strip", vm))
			if naive.On("plant_sse_lie") { // soak plant: the stream tells the browser that a running card does not run
				payload = strings.Replace(payload, `class="live"`, `class="idle"`, 1)
			}
			sseWrite(wr, "", payload)
			return true
		}
	case q.Get("card") != "":
		key := q.Get("card")
		id, _, ok := w.cardRef(r, key)
		if !ok {
			return
		}
		var shown *actVM // the last row pushed on this connection: a repeat of it folds into it
		step = func() bool {
			rows, err := w.DB.Query(ctx, activitySQL+` AND h.id>$2 ORDER BY h.id`, id, lastID)
			if err != nil {
				return false
			}
			defer rows.Close()
			for rows.Next() {
				a, at, action, prev := scanActivity(rows)
				a = w.activityRow(a, at, action, prev)
				lastID = a.ID
				if shown != nil && shown.repeats(a) { // the same system row again: the row on the page grows its count (swapped by its id) instead of a twin being added
					shown.N, shown.Last, shown.OOB = shown.N+1, a.Last, true
					sseWrite(wr, strconv.FormatInt(a.ID, 10), string(w.render("activity_row", shown)))
					continue
				}
				a.N = 1
				shown = &a
				sseWrite(wr, strconv.FormatInt(a.ID, 10), string(w.render("activity_row", a)))
			}
			return true
		}
	case q.Get("cardpanel") != "":
		key := q.Get("cardpanel")
		id, _, ok := w.cardRef(r, key)
		if !ok {
			return
		}
		step = changes(wr, func() (string, error) {
			var fp string
			err := w.DB.QueryRow(ctx, `SELECT md5(c.state||c.state_detail||coalesce(c.engine_node,'')||c.attempts||c.rounds::text||c.priority||c.stage_key||c.backlog_list||c.placement_seq||coalesce(c.step_choice::text,'')||(SELECT coalesce(string_agg(r.id||r.status, ','),'') FROM ao.runs r WHERE r.card_id=c.id)||(SELECT count(*) FROM ao.decisions d WHERE d.card_id=c.id)||`+cardTagsPrint+`||`+cardWaitsPrint+`) FROM ao.cards c WHERE c.id=$1`, id).Scan(&fp)
			if err != nil {
				return "", err
			}
			return fp + w.Core.Fingerprints(ctx, core.SlotCardSide, key), nil // other screens' side sections redraw when their own data changes
		}, func() (template.HTML, error) {
			cp, err := w.cardData(r, u, key)
			if err != nil {
				return "", err
			}
			return w.render("card_panel", cp), nil
		})
	case q.Get("waits") != "":
		key := q.Get("waits")
		id, _, ok := w.cardRef(r, key)
		if !ok {
			return
		}
		step = changes(wr, func() (fp string, err error) {
			err = w.DB.QueryRow(ctx, `SELECT md5(coalesce(string_agg(i.id||':'||(`+ownerOpen+`)::text, ',' ORDER BY i.id),'')) FROM ao.inbox_items i WHERE i.card_id=$1 AND i.status='open' AND i.kind IN ('approval','decision','question')`, id).Scan(&fp)
			return fp, err
		}, func() (template.HTML, error) {
			cp, err := w.cardData(r, u, key)
			if err != nil {
				return "", err
			}
			return w.render("card_waits", cp), nil
		})
	case q.Get("inbox") != "":
		step = w.inboxChanges(wr, r, u)
	default:
		http.Error(wr, "unknown channel", 400)
		return
	}
	if !step() {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			fmt.Fprint(wr, ": ping\n\n")
			wr.(http.Flusher).Flush()
		case <-tick.C:
			if !step() {
				return
			}
		}
	}
}

// inboxChanges is the ?inbox=1 step: the rows again when an item, or a call that waits for this user's Do it, came, went or was read.
func (w *W) inboxChanges(wr http.ResponseWriter, r *http.Request, u *core.User) func() bool {
	f := r.URL.Query().Get("f")
	return changes(wr, func() (fp string, err error) {
		var who int64 // 0: a user who may not decide has no waiting calls
		if u.CanDecide() {
			who = u.ID
		}
		err = w.DB.QueryRow(r.Context(), `SELECT md5(coalesce(string_agg(id||status||unread::text, ',' ORDER BY id),'')
			||'|'||(SELECT coalesce(string_agg(p.id::text, ',' ORDER BY p.id),'') FROM `+core.WaitingCallSQL+` AND $1<>0)) FROM ao.inbox_items WHERE kind<>'notice'`, who).Scan(&fp)
		return fp, err
	}, func() (template.HTML, error) {
		vm, err := w.inboxData(r, u, f, "")
		if err != nil {
			return "", err
		}
		return w.render("inbox_rows", vm), nil
	})
}
