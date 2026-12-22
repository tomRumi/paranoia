package health

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"agent_orchestrator/pkg/boximages"
	"agent_orchestrator/web/core"
)

// fakeBoxes is a box with the images and the last build the test says, and counts the Build presses.
type fakeBoxes struct {
	sts     []boximages.Status
	job     boximages.JobState
	started []int64
	err     error
}

func (f *fakeBoxes) State(context.Context) ([]boximages.Status, boximages.JobState, error) {
	return f.sts, f.job, nil
}
func (f *fakeBoxes) Start(_ context.Context, by int64) error {
	if f.err != nil {
		return f.err
	}
	f.started = append(f.started, by)
	return nil
}

func img(ref, state, use string) boximages.Status {
	return boximages.Status{Image: boximages.Image{Ref: ref, Use: use}, State: state}
}

var owner = &core.User{ID: 7, Role: "owner"}

// The review of PR #48 (findings 1 and 2): a fresh install whose build of the box images failed said nothing until a card blocked, and the owner had no GUI way to build them.
// The Health page has a Box images box: each image with what it is for and whether it is built, the last build in words (its log when it failed), and for the owner one primary
// action, Build missing images, while something needs building. Its tile is red then, and links to the box. A box that has them all shows them built, with no button.
func TestTheBoxImagesBoxShowsEachImageAndBuildsWhatIsMissing(t *testing.T) {
	h := fixtureH(t)
	fb := &fakeBoxes{sts: []boximages.Status{img("localhost/ao-tools-build:1", "missing", "The git helper"), img("localhost/ao-tools-build:2", "stale", "The agents that build"), img("localhost/ao-tools-review:2", "ok", "The agents that review")},
		job: boximages.JobState{State: "failed", Log: "E: Failed to fetch http://snapshot.debian.org/...\n"}}
	h.Boxes = fb
	v := h.boxImages(context.Background(), owner)
	tl := boxImagesTile(v, "now")
	if tl.Dot != "b" || tl.Href != "#box-images" || !strings.Contains(tl.Sub, "localhost/ao-tools-build:1") {
		t.Fatalf("a missing box image is a red tile that names it and links to the box: %+v", tl)
	}
	html, err := h.render("box_images", v)
	if err != nil {
		t.Fatal(err)
	}
	s := string(html)
	for _, want := range []string{`id="box-images"`, `data-image="localhost/ao-tools-build:1" data-state="missing"`, "not built", "out of date", "The git helper", `action="/health/box-images/build"`, "Build missing images", "The last build failed", "snapshot.debian.org"} {
		if !strings.Contains(s, want) {
			t.Fatalf("the box lacks %q:\n%s", want, s)
		}
	}
	page := healthPage{Tiles: []Tile{{Key: "engine", Icon: "pulse", Label: "Engine loop", Val: "1.2 s", Sub: "since the last pass", Source: "the engine's health", At: "now"}, tl}, Boxes: v,
		Services: []svcState{{"broker", "", "answered"}}, ServicesAt: "now"}
	page.Dot, page.Summary = summary(page.Tiles)
	full, err := h.render("health_page", page)
	if err != nil {
		t.Fatal(err)
	}
	write(t, "health-box-images-missing.html", "Health", string(full))
	if strings.Contains(s, "ops/") || strings.Contains(s, ".sh") {
		t.Fatalf("no script path on the page: %s", s)
	}
	member := &core.User{ID: 8, Role: "member"}
	if s, _ := h.render("box_images", h.boxImages(context.Background(), member)); strings.Contains(string(s), "box-images-build") {
		t.Fatal("only the owner gets the Build button")
	}
	fb.sts, fb.job = []boximages.Status{img("localhost/ao-tools-build:1", "ok", "The git helper")}, boximages.JobState{State: "ok"}
	v = h.boxImages(context.Background(), owner)
	if s, _ := h.render("box_images", v); strings.Contains(string(s), "box-images-build") || boxImagesTile(v, "now").Dot != "" {
		t.Fatal("a box that has every image is green and offers no build")
	}
	fb.job = boximages.JobState{State: "running"}
	fb.sts[0].State = "missing"
	v = h.boxImages(context.Background(), owner)
	if full, err := h.render("health_page", healthPage{Tiles: []Tile{boxImagesTile(v, "now")}, Boxes: v}); err == nil {
		write(t, "health-box-images-building.html", "Health", string(full))
	}
	if s, _ := h.render("box_images", v); !strings.Contains(string(s), `hx-trigger="every 5s"`) || strings.Contains(string(s), "box-images-build") {
		t.Fatal("a running build shows its progress, updates by itself and offers no second build")
	}
}

// Build is the owner's: it starts the build (recorded as theirs) and comes back to the box; anyone else is refused.
func TestBuildStartsTheBuildForTheOwnerOnly(t *testing.T) {
	h := fixtureH(t)
	fb := &fakeBoxes{}
	h.Boxes = fb
	w := httptest.NewRecorder()
	h.buildBoxImages(w, httptest.NewRequest("POST", "/health/box-images/build", nil), &core.User{ID: 8, Role: "member"})
	if w.Code != http.StatusForbidden || len(fb.started) != 0 {
		t.Fatalf("a member's press: %d, started %v", w.Code, fb.started)
	}
	w = httptest.NewRecorder()
	h.buildBoxImages(w, httptest.NewRequest("POST", "/health/box-images/build", nil), owner)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/health#box-images" || len(fb.started) != 1 || fb.started[0] != 7 {
		t.Fatalf("the owner's press starts the build as theirs and comes back to the box: %d %q %v", w.Code, w.Header().Get("Location"), fb.started)
	}
}

// Review round 2: the top Box images tile lagged the box until a reload. The box's own poll (every 5 s while a build runs) also carries the tile, swapped out of band, so the tile
// follows the box, and the last answer (the build ended) carries it too.
func TestTheBoxPollAlsoUpdatesTheTopTile(t *testing.T) {
	h := fixtureH(t)
	fb := &fakeBoxes{sts: []boximages.Status{img("localhost/ao-tools-build:1", "missing", "The git helper")}, job: boximages.JobState{State: "running"}}
	h.Boxes = fb
	get := func() string {
		w := httptest.NewRecorder()
		h.boxImagesBox(w, httptest.NewRequest("GET", "/health/box-images", nil), owner)
		return w.Body.String()
	}
	s := get()
	if !strings.Contains(s, `id="tile-box-images"`) || !strings.Contains(s, `hx-swap-oob="true"`) || !strings.Contains(s, `data-tile="box-images"`) || !strings.Contains(s, ">building<") {
		t.Fatalf("the poll answers with the box and the tile, the tile says building:\n%s", s)
	}
	fb.sts, fb.job = []boximages.Status{img("localhost/ao-tools-build:1", "ok", "The git helper")}, boximages.JobState{State: "ok"}
	s = get()
	if !strings.Contains(s, `id="tile-box-images"`) || !strings.Contains(s, ">ready<") || strings.Contains(s, `hx-trigger="every 5s"`) {
		t.Fatalf("when the build ends the last answer shows the tile ready and stops the poll:\n%s", s)
	}
	page, err := h.render("health_page", healthPage{Tiles: []Tile{boxImagesTile(h.boxImages(context.Background(), owner), "now")}, Boxes: h.boxImages(context.Background(), owner)})
	if err != nil || !strings.Contains(string(page), `id="tile-box-images"`) || strings.Contains(string(page), `hx-swap-oob`) {
		t.Fatalf("the page's own tile has the id the poll swaps by, and is not an out-of-band copy: %v", err)
	}
}
