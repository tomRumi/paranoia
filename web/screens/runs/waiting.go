package runs

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"agent_orchestrator/pkg/progress"
	"agent_orchestrator/web/core"
)

// Jobs says the line is the harness's list of open background jobs; the other wait lines are stops.
func (l Line) Jobs() bool { return l.Kind == "wait" && strings.HasPrefix(l.Text, "background jobs: ") }

// waitView is the run page's line about a run that only waits for its background jobs. While the run is live the element asks for itself again, shown or not.
type waitView struct {
	ID         int64
	Live, On   bool
	Job, Since string
	More       int
}

func (r *R) waitOf(ctx context.Context, id int64, live bool) waitView {
	v := waitView{ID: id, Live: live}
	if !live {
		return v
	}
	w, on, err := progress.Waiting(ctx, r.DB, id)
	if err != nil || !on {
		return v
	}
	v.On, v.More, v.Since = true, w.More, w.Since.UTC().Format("15:04 UTC")
	if job, err := r.logs().Clean(ctx, id, []byte(w.Job)); err != nil {
		v.Job = withheld
	} else {
		v.Job = string(job)
	}
	return v
}

func (r *R) waiting(w http.ResponseWriter, q *http.Request, u *core.User) {
	id, err := strconv.ParseInt(q.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, q)
		return
	}
	var live bool
	if err := r.DB.QueryRow(q.Context(), `SELECT status IN ('starting','running') FROM ao.runs WHERE id=$1`, id).Scan(&live); err == pgx.ErrNoRows {
		http.NotFound(w, q)
		return
	} else if err != nil {
		http.Error(w, "database is not answering", 503)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(r.render("run_waiting", r.waitOf(q.Context(), id, live))))
}
