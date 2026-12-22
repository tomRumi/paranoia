// Package image is the project's image page: the Containerfile and build hosts the owner edits (versioned), the builds with their logs, and the pinned one (design-fn-image.md).
// The recipe, the checks, the build and the pin are pkg/imagebuild's; this page only shows them and passes the owner's presses on.
package image

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/imagebuild"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

//go:embed image.html
var pageTpl string

// Builder starts a build and reads its log: *imagebuild.Runner.
type Builder interface {
	Start(ctx context.Context, projectID, by int64) (int64, error)
	Log(id int64, max int64) string
}

// Deps are what the page needs. Builds nil: this instance has no walls, so it cannot build (the page says so; the recipe can still be edited).
type Deps struct {
	Core   *core.Server
	DB     *pgxpool.Pool
	Builds Builder
	// Checker reads from the environment's image what the harnesses need (Check); nil: the page shows the last check and offers none
	Checker *imagebuild.Checker
	Never   func(ctx context.Context) ([]string, error) // the egress never list (settings egress_never_hosts)
	Redact  func([]byte) []byte                         // what a build's log goes through before it is shown (the journal patterns; a build is given no secret, so no run's values apply)
}

type S struct {
	Deps
	tpl *template.Template
}

// Register adds the routes.
func Register(d Deps) *S {
	s := &S{Deps: d, tpl: template.Must(template.New("").Funcs(core.Funcs()).Parse(pageTpl))}
	m, a := d.Core.Mux, d.Core.Auth
	m.HandleFunc("GET /projects/{slug}/environment/image", a(true, s.page))
	m.HandleFunc("POST /projects/{slug}/environment/image", a(false, s.save))
	m.HandleFunc("POST /projects/{slug}/environment/image/build", a(false, s.build))
	m.HandleFunc("POST /projects/{slug}/environment/image/retry", a(false, s.retry))
	m.HandleFunc("GET /projects/{slug}/environment/image/builds/{id}", a(true, s.buildPage))
	m.HandleFunc("POST /projects/{slug}/environment/image/builds/{id}/pin", a(false, s.pin))
	m.HandleFunc("POST /projects/{slug}/environment/image/check", a(false, s.check))
	// the Image tab became the Image page of Environment (design v3 M4 §4): its old addresses answer 308 there (a POST keeps its method and form)
	moved := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/projects/"+r.PathValue("slug")+"/environment/image"+strings.TrimPrefix(r.URL.Path, "/projects/"+r.PathValue("slug")+"/image"), http.StatusPermanentRedirect)
	}
	m.HandleFunc("/projects/{slug}/image", moved)
	m.HandleFunc("/projects/{slug}/image/", moved)
	return s
}

// imagePath is the project's Image page, a page of its Environment.
func imagePath(slug string) string { return "/projects/" + slug + "/environment/image" }

func (s *S) project(r *http.Request) (int64, string, bool) {
	slug := r.PathValue("slug")
	var id int64
	// the system project has no image page: its env (the deputy's workplace) keeps the image set in its env editor, and a build pin would replace it
	return id, slug, s.DB.QueryRow(r.Context(), `SELECT p.id FROM ao.projects p WHERE p.slug=$1 AND `+store.ListedProjectSQL, slug).Scan(&id) == nil
}

func (s *S) render(w http.ResponseWriter, r *http.Request, u *core.User, status int, title, slug string, crumb string, tpl string, data map[string]any) {
	data["Slug"], data["CanEdit"], data["CanBuild"] = slug, u.CanDecide(), s.Builds != nil
	var b bytes.Buffer
	if err := s.tpl.ExecuteTemplate(&b, tpl, data); err != nil {
		b.Reset()
		b.WriteString("<pre>template error: " + template.HTMLEscapeString(err.Error()) + "</pre>")
	}
	crumbs := []core.Crumb{{Label: "Projects", Href: "/projects"}, {Label: slug, Href: "/projects/" + slug}, {Label: "Container", Href: "/projects/" + slug + "/container"}, {Label: "Image", Href: imagePath(slug)}}
	if crumb != "" {
		crumbs = append(crumbs, core.Crumb{Label: crumb})
	}
	s.Core.Render(w, r, u, status, core.Page{Title: title, Crumbs: crumbs, Body: template.HTML(b.String())})
}

func (s *S) page(w http.ResponseWriter, r *http.Request, u *core.User) { s.show(w, r, u, 200, "") }

func (s *S) show(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal string) {
	s.showFix(w, r, u, status, refusal, "", "")
}

// showFix is show with a refusal that links to the page or field that fixes it.
func (s *S) showFix(w http.ResponseWriter, r *http.Request, u *core.User, status int, refusal, href, label string) {
	id, slug, ok := s.project(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	vers, err := imagebuild.Versions(ctx, s.DB, id)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	builds, err := imagebuild.Builds(ctx, s.DB, id, 20)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	pin, pinned, err := imagebuild.Pinned(ctx, s.DB, id)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	stacks, err := imagebuild.Stacks()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	// what the image the project's env holds now (a build, the template's or one pinned by hand) was found to hold: read from the image itself, never from a label
	ref, digest, err := imagebuild.EnvImage(ctx, s.DB, id)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	img, err := imagebuild.State(ctx, s.DB, ref, digest)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	// a project with no recipe yet starts on the default stack with nothing of its own (design v3 M4 §7): what its env holds from the template
	stack, file, hosts, bases := imagebuild.DefaultStack, imagebuild.EmptyPart, "", ""
	if len(vers) > 0 {
		stack, file, hosts, bases = vers[0].Stack, vers[0].Containerfile, strings.Join(vers[0].Hosts, "\n"), strings.Join(vers[0].Bases, "\n")
	}
	if refusal != "" { // the owner's text stays in the form
		stack, file, hosts, bases = r.PostForm.Get("stack"), r.PostForm.Get("containerfile"), r.PostForm.Get("build_hosts"), r.PostForm.Get("bases")
	}
	running := len(builds) > 0 && builds[0].Status == "running"
	s.render(w, r, u, status, slug+" image", slug, "", "page", map[string]any{"Stack": stack, "Stacks": stacks, "StackChanged": pinned && pin.StackChanged(), "File": file, "Hosts": hosts, "Bases": bases, "Versions": vers, "Builds": builds, "Pin": pin, "Pinned": pinned,
		"Running": running, "Refusal": refusal, "RefusalHref": href, "RefusalLabel": label, "Image": img, "CanCheck": s.Checker != nil && digest != "", "CheckedNow": r.URL.Query().Get("checked") != "", "Saved": r.URL.Query().Get("saved"), "PinnedVersion": r.URL.Query().Get("pinned"), "Started": r.URL.Query().Get("started"), "Fresh": len(vers) == 0})
}

// save makes the form the next version; with action=build it then starts a build of it.
func (s *S) save(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can change the project's image.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	id, slug, ok := s.project(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	var never []string
	if s.Never != nil {
		var err error
		if never, err = s.Never(r.Context()); err != nil {
			s.refused(w, r, u, err)
			return
		}
	}
	v, err := imagebuild.Save(r.Context(), s.DB, id, u.ID, imagebuild.Recipe{Stack: r.PostForm.Get("stack"), File: r.PostForm.Get("containerfile"),
		Hosts: imagebuild.ParseHosts(r.PostForm.Get("build_hosts")), Bases: imagebuild.ParseHosts(r.PostForm.Get("bases")), Note: strings.TrimSpace(r.PostForm.Get("note"))}, never)
	if err != nil {
		s.refused(w, r, u, err)
		return
	}
	if r.PostForm.Get("action") == "build" {
		s.startBuild(w, r, u, id, slug)
		return
	}
	http.Redirect(w, r, imagePath(slug)+"?saved="+strconv.Itoa(v), http.StatusSeeOther)
}

func (s *S) build(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can build the project's image.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	id, slug, ok := s.project(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.startBuild(w, r, u, id, slug)
}

// retry is the Retry of the readiness finding "the image could not be built": a project with no recipe yet gets the one its Image page shows (the default stack, nothing of its own), then
// the build runs again. A project that has a recipe builds it as it is.
func (s *S) retry(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can build the project's image.", http.StatusForbidden)
		return
	}
	id, slug, ok := s.project(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if vers, err := imagebuild.Versions(r.Context(), s.DB, id); err != nil {
		http.Error(w, err.Error(), 500)
		return
	} else if len(vers) == 0 {
		var never []string
		if s.Never != nil {
			if never, err = s.Never(r.Context()); err != nil {
				s.refused(w, r, u, err)
				return
			}
		}
		if _, err := imagebuild.Save(r.Context(), s.DB, id, u.ID, imagebuild.Recipe{Stack: imagebuild.DefaultStack, File: imagebuild.EmptyPart}, never); err != nil {
			s.refused(w, r, u, err)
			return
		}
	}
	s.startBuild(w, r, u, id, slug)
}

func (s *S) startBuild(w http.ResponseWriter, r *http.Request, u *core.User, id int64, slug string) {
	if s.Builds == nil {
		s.refused(w, r, u, contract.Refuse(503, "This instance is not set up to build images (no holder or builder image, AO_HOLDER_IMAGE and AO_BUILDER_IMAGE)."))
		return
	}
	b, err := s.Builds.Start(r.Context(), id, u.ID)
	if err != nil && b == 0 {
		s.refused(w, r, u, err)
		return
	}
	http.Redirect(w, r, imagePath(slug)+"/builds/"+strconv.FormatInt(b, 10), http.StatusSeeOther) // a build that failed to start has its row and its reason: its page shows them
}

func (s *S) refused(w http.ResponseWriter, r *http.Request, u *core.User, err error) {
	code, text := 500, err.Error()
	var rf contract.Refusal
	if errors.As(err, &rf) {
		code, text = rf.Code, rf.Text
	}
	s.show(w, r, u, code, text)
}

// buildPage shows one build and its log; while it runs, the log part polls itself every 2 s (htmx, as the chat thread does). With ?part=log only that part is sent.
func (s *S) buildPage(w http.ResponseWriter, r *http.Request, u *core.User) {
	id, slug, ok := s.project(r)
	bid, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if !ok || err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := imagebuild.One(r.Context(), s.DB, id, bid)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	log := ""
	if s.Builds != nil && s.Redact != nil { // no redactor, no log: text that could not be cleaned is not shown
		log = string(s.Redact([]byte(s.Builds.Log(bid, 256<<10))))
	}
	refused, rerr := imagebuild.Refusals(r.Context(), s.DB, bid)
	data := map[string]any{"B": b, "Log": log, "Refused": refused, "RefusedErr": rerr != nil, "Self": imagePath(slug) + "/builds/" + r.PathValue("id"), "CanPin": u.CanDecide() && b.Status == "ok" && !b.Removed && !b.Pinned}
	if r.URL.Query().Get("part") == "refused" {
		s.tpl.ExecuteTemplate(w, "refused", data)
		return
	}
	if r.URL.Query().Get("part") == "log" {
		data["Slug"] = slug
		s.tpl.ExecuteTemplate(w, "log", data)
		return
	}
	s.render(w, r, u, 200, slug+" image build "+r.PathValue("id"), slug, "Build "+r.PathValue("id"), "build", data)
}

// check reads from the image the project's env holds now what the installed harnesses need, and records it (imagebuild.Checker); the owner's alone.
func (s *S) check(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can check the project's image.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	id, slug, ok := s.project(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if s.Checker == nil {
		s.refused(w, r, u, contract.Refuse(503, "This instance cannot start images to check them."))
		return
	}
	ref, digest, err := imagebuild.EnvImage(r.Context(), s.DB, id)
	if err == nil && digest == "" {
		err = errors.New("the environment's image has no digest recorded")
	}
	if err == nil {
		_, err = s.Checker.Check(r.Context(), ref, digest)
	}
	if err != nil {
		f := checkRefusal(err)
		s.showFix(w, r, u, 422, f.Words, f.Href, f.Label)
		return
	}
	http.Redirect(w, r, imagePath(slug)+"?checked=1", http.StatusSeeOther)
}

// pin makes an earlier ok build the project's image again (a rollback); the owner's alone. imagebuild.PinBuild and the trigger of migration 0680 hold the rule.
func (s *S) pin(w http.ResponseWriter, r *http.Request, u *core.User) {
	if !u.CanDecide() {
		http.Error(w, "Only the owner can pin the project's image.", http.StatusForbidden)
		return
	}
	r.ParseForm()
	id, slug, ok := s.project(r)
	bid, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if !ok || err != nil {
		http.NotFound(w, r)
		return
	}
	if err := imagebuild.PinBuild(r.Context(), s.DB, id, bid, u.ID); err != nil {
		s.refused(w, r, u, err)
		return
	}
	http.Redirect(w, r, imagePath(slug), http.StatusSeeOther)
}
