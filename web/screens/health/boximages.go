package health

import (
	"context"
	"net/http"
	"strings"
	"time"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/web/core"
)

// BoxImages is the box images of this instance (cmd/ao boxImages): what the box has of each (pkg/boximages State) and the build the Build button starts (a unit that builds what
// is missing or stale, and records who pressed it). nil: this instance does not build them, and the page says so.
type BoxImages interface {
	State(ctx context.Context) ([]boximages.Status, boximages.JobState, error)
	Start(ctx context.Context, by int64) error
}

// boxImagesView is the Box images box: one row per image, the last build, and the Build button when something needs building or the last build failed.
type boxImagesView struct {
	Rows     []boxImageRow
	Job      string // the last build in words, "" none
	JobBad   bool
	Log      string // the end of a failed build's log
	Running  bool
	CanBuild bool // the owner, and there is something to build
	Need     bool
	Err      string // why reading or starting failed
	Off      bool   // this instance does not build box images
}

type boxImageRow struct {
	Ref, State, Words, Use string
}

func (h *H) boxImages(ctx context.Context, u *core.User) boxImagesView {
	if h.Boxes == nil {
		return boxImagesView{Off: true}
	}
	sts, job, err := h.Boxes.State(ctx)
	v := boxImagesView{Running: job.State == "running"}
	if err != nil {
		v.Err = "The images cannot be read: " + oneLine(err.Error())
	}
	for _, s := range sts {
		r := boxImageRow{Ref: s.Ref, State: s.State, Use: s.Use}
		switch s.State {
		case "ok":
			r.Words = "built"
		case "missing":
			r.Words, v.Need = "not built", true
		default:
			r.Words, v.Need = "out of date", true
		}
		v.Rows = append(v.Rows, r)
	}
	switch job.State {
	case "running":
		v.Job = "Building the images that are missing or out of date. This takes a few minutes; this box updates by itself."
	case "failed":
		v.Job, v.JobBad, v.Log = "The last build failed. Its log ends below; fix the cause (often the network to the package mirrors), then Build again.", true, job.Log
	case "ok":
		v.Job = "The last build ended well."
	}
	v.CanBuild = u != nil && u.CanDecide() && !v.Running && (v.Need || v.JobBad)
	return v
}

// boxImagesTile is the tile of the Box images box: ready when every image is built from its recipe.
func boxImagesTile(v boxImagesView, now string) Tile {
	t := Tile{Key: "box-images", Icon: "box", Label: "Box images", Source: "this box's podman and the release's image list", At: now, Href: "#box-images"}
	var need []string
	for _, r := range v.Rows {
		if r.State != "ok" {
			need = append(need, r.Ref)
		}
	}
	switch {
	case v.Off:
		t.Val, t.Dot, t.Sub = "not built here", "n", "This instance does not build the box images."
	case v.Err != "":
		t.Val, t.Dot, t.Sub = "no reading", "b", v.Err
	case v.Running:
		t.Val, t.Dot, t.Sub = "building", "w", strings.Join(need, ", ")
	case len(need) > 0:
		t.Val, t.Dot, t.Sub = "not ready", "b", "Not built or out of date: "+strings.Join(need, ", ")+". No card of a project with code runs until they are built."
	default:
		t.Val, t.Sub = "ready", "Every image is built from this release's recipe"
	}
	return t
}

func (h *H) boxImagesBox(w http.ResponseWriter, r *http.Request, u *core.User) {
	v := h.boxImages(r.Context(), u)
	body, err := h.render("box_images", v)
	if err != nil {
		http.Error(w, "template error", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(body))
	// the top tile follows the box: the same poll carries it, swapped in place by its id
	tile := boxImagesTile(v, h.clock(time.Now()))
	tile.Oob = true
	if t, err := h.render("tile", tile); err == nil {
		w.Write([]byte(t))
	}
}

// buildBoxImages is the Build button: the owner starts the build of what is missing or stale. The page comes back to the box, which shows the build running.
func (h *H) buildBoxImages(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can build the box images.", http.StatusForbidden)
		return
	}
	if h.Boxes == nil {
		http.Error(w, "This instance does not build the box images.", http.StatusServiceUnavailable)
		return
	}
	if err := h.Boxes.Start(r.Context(), u.ID); err != nil {
		v := h.boxImages(r.Context(), u)
		v.Err = "Not started: " + oneLine(err.Error())
		h.pageWith(w, r, u, &v)
		return
	}
	http.Redirect(w, r, boximages.Fix, http.StatusSeeOther)
}
