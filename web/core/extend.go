package core

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The shell's extension points (web/README.md): a screen makes its nav item live, adds a section to a shared page and brings its own stylesheet, all from its Register,
// so a new screen adds files and one Register line in cmd/ao/serve.go and edits nothing shared.

// navOrder is the sidebar (the "Menu" of the structure design), in its order. An item is shown only once a screen calls Live for its key: the sidebar never holds a label without a working target.
// A Group header is shown above its first live item and covers the items after it; the group "-" has no label (a divider). A Foot item sits in the sidebar's footer beside Settings.
// Paths are the URL paths (whole segments) that belong to the item: the current item is the one with the longest path that the request path is at or under (navOn).
var navOrder = []navItem{
	{Group: "Work", Key: "inbox", Label: "Inbox", Icon: "inbox", Paths: []string{"/inbox"}}, {Key: "board", Label: "Board", Icon: "board", Paths: []string{"/board", "/card"}},
	{Key: "decisions", Label: "Decisions", Icon: "decide", Paths: []string{"/decisions"}}, {Key: "chat", Label: "Chat", Icon: "chat", Paths: []string{"/chat"}},
	{Group: groupBare, Key: "projects", Label: "Projects", Icon: "folder", Paths: []string{"/projects"}},
	{Key: "workflows", Label: "Workflows", Icon: "flow", Paths: []string{"/workflows"}}, {Key: "agents", Label: "Agents", Icon: "bot", Paths: []string{"/agents"}},
	{Group: "Resources", Key: "providers", Label: "Models", Icon: "cmd", Paths: []string{"/integrations/providers"}},
	{Key: "tool-servers", Label: "Tool servers", Icon: "plug", Paths: []string{"/integrations/tools"}}, {Key: "memory", Label: "Memory", Icon: "db", Paths: []string{"/memory"}},
	{Key: "code-hosts", Label: "Code hosts", Icon: "branch", Paths: []string{"/integrations/code-hosts"}}, {Key: "credentials", Label: "Credentials", Icon: "key", Paths: []string{"/integrations/credentials"}},
	{Key: "skill-sources", Label: "Skills", Icon: "book", Paths: []string{"/integrations/skills", "/skills"}}, // /skills/<name>: a local skill's editor
	{Key: "environments", Label: "Defaults for new projects", Icon: "box", Paths: []string{"/integrations/defaults"}},
	{Group: "Operate", Key: "runs", Label: "Runs", Icon: "play", Paths: []string{"/runs"}}, {Key: "health", Label: "Health", Icon: "pulse", Paths: []string{"/health"}}, {Key: "activity", Label: "Activity", Icon: "list"},
	{Key: "setup", Label: "Setup", Icon: "bot", Paths: []string{"/setup", "/providers"}, Foot: true},
	{Key: "settings", Label: "Settings", Icon: "gear", Paths: []string{"/settings"}, Foot: true}, // limits, update, the deputy-owner's switches
}

// groupBare is the Group of an item that starts a section with no label: the sidebar draws a divider.
const groupBare = "-"

// navOn is the key of the sidebar item a request path is in: the longest of the items' Paths that the path is at or under, "" for none. One rule for every
// screen, so a screen does not name its own item: the page cannot disagree with the URL. /projects/{slug}/... is in Projects whichever package draws it (so /projects/x/memory is not Memory).
func navOn(path string) string {
	key, best := "", 0
	for _, n := range navOrder {
		for _, p := range n.Paths {
			if (path == p || strings.HasPrefix(path, p+"/")) && len(p) > best {
				key, best = n.Key, len(p)
			}
		}
	}
	return key
}

// Live makes the nav item key a link to href. Call it from a screen's Register; an unknown key, a second Live for a key, or a call after Handler is a programming error and panics at start.
func (s *Server) Live(key, href string) {
	s.unsealed("Live")
	for _, n := range navOrder {
		if n.Key == key {
			if _, dup := s.live[key]; dup {
				panic("core.Live: twice " + key)
			}
			s.live[key] = href
			return
		}
	}
	panic("core.Live: no nav item " + key)
}

// LiveOwner is Live for a page only the owner may open (a member sees no names there, Credentials): the item is left out of a member's sidebar.
func (s *Server) LiveOwner(key, href string) {
	s.Live(key, href)
	if s.ownerOnly == nil {
		s.ownerOnly = map[string]bool{}
	}
	s.ownerOnly[key] = true
}

// navFor is nav without the owner's own items for a user who is not the owner.
func (s *Server) navFor(u *User, inbox, decide int) []navItem {
	all := s.nav(inbox, decide)
	if u.CanDecide() || len(s.ownerOnly) == 0 {
		return all
	}
	var out []navItem
	group := ""
	for _, n := range all {
		if n.Group != "" {
			group = n.Group
		}
		if s.ownerOnly[n.Key] {
			continue
		}
		if group != "" && !n.Foot { // the group header moves to the first item shown
			n.Group, group = group, ""
		}
		out = append(out, n)
	}
	return out
}

// unsealed panics once Handler has been called: the shell's registrations are read without locks while it serves, so they all happen in Register, before.
func (s *Server) unsealed(what string) {
	if s.sealed {
		panic("core." + what + ": called after Handler(); register in Register")
	}
}

func (s *Server) nav(inbox, decide int) []navItem {
	var out []navItem
	group := ""
	for _, n := range navOrder {
		if n.Group != "" {
			group = n.Group // a group header waits for its first live item
		}
		h, ok := s.live[n.Key]
		if !ok {
			continue
		}
		if !n.Foot {
			n.Group, group = group, ""
		}
		n.Href, n.Live = h, true
		if n.Key == "inbox" {
			n.Count, n.Decide = inbox, decide
		}
		out = append(out, n)
	}
	return out
}

// The named places on shared pages where other screens add a block.
const (
	SlotCardSide = "card"      // card page, side panel, after Execution log (redrawn with the live panel)
	SlotCardMain = "card-main" // card page, main column, after the notes and attachments, before Activity
	SlotRun      = "run"       // run page, after Tool calls
	SlotHealth   = "health"    // status page (/health), in order after the page's own tiles
)

// Section draws one block of a shared page for the signed-in user u and key (the card key such as DEMO-3, the run id such as 42, "" on the status page).
type Section func(ctx context.Context, u *User, key string) (template.HTML, error)

// Fingerprint returns a short string that changes whenever the section's own data for key changes (an md5 from one cheap query, say). The card page's live panel
// folds the SlotCardSide fingerprints into its own and redraws when any of them changes; without one, a section redraws only when the card itself changes.
type Fingerprint func(ctx context.Context, key string) (string, error)

// SectionDef is one registration: where, in which order, its name for the failure line, how to draw it, and optionally how to tell that its data changed.
type SectionDef struct {
	Slot        string
	Order       int    // ascending; one order number per slot
	Name        string // shown to the user if it fails: "could not load <Name>; logged"
	Draw        Section
	Fingerprint Fingerprint // optional; read by the live redraw of SlotCardSide only
}

// SectionTimeout bounds one section's draw (and one fingerprint read): the context it gets ends after it, so a slow query fails that section, not the page.
var SectionTimeout = 2 * time.Second

// AddSection registers d. Call it from a screen's Register. An unknown slot, a missing Name or Draw, an order already taken in the slot, or a call after Handler panics at start.
func (s *Server) AddSection(d SectionDef) {
	s.unsealed("AddSection")
	switch d.Slot {
	case SlotCardSide, SlotCardMain, SlotRun, SlotHealth:
	default:
		panic("core.AddSection: no slot " + d.Slot)
	}
	if d.Name == "" || d.Draw == nil {
		panic("core.AddSection: a section needs a Name and a Draw")
	}
	for _, o := range s.sections[d.Slot] {
		if o.Order == d.Order {
			panic(fmt.Sprintf("core.AddSection: order %d is taken in slot %s by %s", d.Order, d.Slot, o.Name))
		}
	}
	l := append(s.sections[d.Slot], d)
	sort.Slice(l, func(i, j int) bool { return l[i].Order < l[j].Order })
	s.sections[d.Slot] = l
}

// Sections draws the slot's sections for u and key, in order. A section that fails, panics or runs past SectionTimeout is logged (slot, name, key, error, and the stack
// for a panic) and draws one short warning line in its place; the page always renders.
func (s *Server) Sections(ctx context.Context, slot string, u *User, key string) template.HTML {
	var b strings.Builder
	for _, d := range s.sections[slot] {
		h, err := runSection(ctx, d, u, key)
		if err != nil {
			b.WriteString(`<div class="sm" data-section-error="1"><span class="spill warn">could not load ` + template.HTMLEscapeString(d.Name) + `; logged</span></div>`)
			continue
		}
		b.WriteString(string(h))
	}
	return template.HTML(b.String())
}

// Fingerprints is the slot's sections' fingerprints for key, joined; a fingerprint that fails reads as "!" (so a section that starts failing redraws, once, into its warning line).
func (s *Server) Fingerprints(ctx context.Context, slot, key string) string {
	var b strings.Builder
	for _, d := range s.sections[slot] {
		if d.Fingerprint == nil {
			continue
		}
		fp, err := guard(ctx, slot, d.Name, key, func(c context.Context) (string, error) { return d.Fingerprint(c, key) })
		if err != nil {
			fp = "!"
		}
		b.WriteString(d.Name + "=" + fp + ";")
	}
	return b.String()
}

func runSection(ctx context.Context, d SectionDef, u *User, key string) (template.HTML, error) {
	return guard(ctx, d.Slot, d.Name, key, func(c context.Context) (template.HTML, error) { return d.Draw(c, u, key) })
}

// guard runs one call of another screen's code with SectionTimeout, turns a panic into an error, and logs any failure.
func guard[T any](ctx context.Context, slot, name, key string, f func(context.Context) (T, error)) (v T, err error) {
	c, cancel := context.WithTimeout(ctx, SectionTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			var zero T
			v, err = zero, fmt.Errorf("panic: %v", p)
			log.Printf("section %s/%s key=%q: %v\n%s", slot, name, key, err, debug.Stack())
		} else if err != nil {
			log.Printf("section %s/%s key=%q: %v", slot, name, key, err)
		}
	}()
	return f(c)
}

// Badge is a small chip another screen adds to a card on the board (the deputy-owner's check verdict, say). Class is one of the shared chip classes (ok, bad, high, or "").
type Badge struct{ Text, Class, Title string }

// BadgeSource returns the badges of a project's cards by card key, from one query for the whole board.
type BadgeSource func(ctx context.Context, project string) (map[string][]Badge, error)

type badgeDef struct {
	name string
	f    BadgeSource
}

// AddBadges registers a source of board card badges. Call it from a screen's Register; a missing name or function, or a call after Handler, panics at start.
func (s *Server) AddBadges(name string, f BadgeSource) {
	s.unsealed("AddBadges")
	if name == "" || f == nil {
		panic("core.AddBadges: a source needs a name and a function")
	}
	s.badges = append(s.badges, badgeDef{name, f})
}

// Badges is every source's badges for the project's board, by card key. A source that fails, panics or runs past SectionTimeout is logged and left out: the board always draws.
func (s *Server) Badges(ctx context.Context, project string) map[string][]Badge {
	out := map[string][]Badge{}
	for _, d := range s.badges {
		m, err := guard(ctx, "board", d.name, project, func(c context.Context) (map[string][]Badge, error) { return d.f(c, project) })
		if err != nil {
			continue
		}
		for k, v := range m {
			out[k] = append(out[k], v...)
		}
	}
	return out
}

// Stylesheet adds a screen's own CSS, served at /static/screens/<name>.css and linked on every shell page after app.css. Scope its rules to the screen's own classes;
// shared tokens and components stay in app.css.
func (s *Server) Stylesheet(name string, css []byte) {
	s.unsealed("Stylesheet")
	if name == "" || strings.ContainsAny(name, "/.") {
		panic("core.Stylesheet: bad name " + name)
	}
	if _, dup := s.css[name]; dup {
		panic("core.Stylesheet: twice " + name)
	}
	s.css[name] = css
	s.sheets = append(s.sheets, "/static/screens/"+name+".css")
	sort.Strings(s.sheets)
}

func (s *Server) screenCSS(w http.ResponseWriter, r *http.Request) {
	css, ok := s.css[strings.TrimSuffix(r.PathValue("file"), ".css")]
	if !ok || !strings.HasSuffix(r.PathValue("file"), ".css") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Write(css)
}

// Env is what a screen's Register gets: one struct, built once in cmd/ao startEngine, so a screen that needs more of the instance reads a field here instead of editing serve.go.
// web/core may import only what ci/imports.txt allows it, so the instance's parts from other packages are typed any; each comment names the concrete type to assert.
type Env struct {
	Core   *Server
	DB     *pgxpool.Pool
	Eng    any      // engine.Engine (pkg/engine): commands, placement, health
	Admin  any      // broker.AdminClient (pkg/broker): the broker's admin socket (tokens, connector and memory calls)
	Mem    any      // memory calls through the broker: has MemoryCall(ctx, ns string, kind memory.Kind, tool string, args map[string]any) (string, error)
	Cards  any      // *store.Cards (pkg/store): cards, notes, attachments
	RunDir string   // <RunDir>/<container name>/outbox holds a run's files
	Files  string   // the artifacts directory
	Redact Redactor // takes a run's own secrets out of text before it is shown
	Probes any      // ready.Probes (pkg/ready): the readiness probes of this instance, for the status page (MemoryUp nil when the instance has no memory service)
	Squid  string   // the egress proxy's container whose log pkg/egress collects: the launcher's own (cmd/ao proxyLogOf, AO_SQUID default ao-squid); "": no walls, no proxy, no collector
}

// Redactor is the broker's side of showing a run: the text back without the run's own secrets, or an error, in which case nothing of the text is shown.
type Redactor interface {
	Redact(ctx context.Context, runKey string, text []byte) ([]byte, error)
}
