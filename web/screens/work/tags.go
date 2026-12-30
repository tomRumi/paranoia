package work

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/store"
	"agent_orchestrator/web/core"
)

// tagShown is the most tags the board's row shows before the rest go behind "more"; app.js moves more of them there when the window has no room for one line.
const tagShown = 6

// tagChip is a tag as a page draws it: Href is the board filtered to it, or (On) the board without the filter.
type tagChip struct {
	store.Tag
	Href  string
	On    bool
	Class string // "d-none" on the copy that "more" holds of a chip the row shows
}

// tagRow is the board's row of tags: those in use on the shown cards, the most used first and the chosen one before them.
type tagRow struct {
	Shown, More []tagChip
	Rest        []tagChip // what "more" holds: every chip, those of the row hidden
	Gone        string    // set when the address names a tag the project does not have: the board without the filter
	OOB         bool
}

// boardHref is the board's address for a scope and a tag filter.
func boardHref(slug, scope, tag string) string {
	q := url.Values{}
	if scope != "" {
		q.Set("scope", scope)
	}
	if tag != "" {
		q.Set("tag", tag)
	}
	if len(q) == 0 {
		return "/board/" + slug
	}
	return "/board/" + slug + "?" + q.Encode()
}

// tagChips draws a card's tags for a board at this scope.
func tagChips(tags []store.Tag, slug, scope string) []tagChip {
	out := make([]tagChip, len(tags))
	for i, t := range tags {
		out[i] = tagChip{Tag: t, Href: boardHref(slug, scope, strconv.FormatInt(t.ID, 10))}
	}
	return out
}

// boardTagRow builds the row from the cards the scope keeps (before the tag filter, so another tag can be chosen). chosen is the address's tag, 0 when it names none.
func boardTagRow(all []store.Tag, inScope [][]store.Tag, chosen int64, slug, scope string) tagRow {
	used := map[int64]int{}
	for _, tags := range inScope {
		for _, t := range tags {
			used[t.ID]++
		}
	}
	list := slices.DeleteFunc(slices.Clone(all), func(t store.Tag) bool { return used[t.ID] == 0 && t.ID != chosen })
	first := func(t store.Tag) int {
		if t.ID == chosen {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(list, func(a, b store.Tag) int { return cmp.Or(first(a)-first(b), used[b.ID]-used[a.ID]) })
	chips := tagChips(list, slug, scope)
	for i := range chips {
		if chips[i].ID == chosen {
			chips[i].On, chips[i].Href = true, boardHref(slug, scope, "")
		}
	}
	n := min(len(chips), tagShown)
	row := tagRow{Shown: chips[:n], More: chips[n:], Rest: slices.Clone(chips)}
	for i := range n {
		row.Rest[i].Class = "d-none"
	}
	return row
}

// typedTags are the tag fields of a form: one name per field, or several with commas between them.
func typedTags(fields []string) []string {
	var out []string
	for _, f := range fields {
		for _, n := range strings.Split(f, ",") {
			if n = store.CleanTag(n); n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

// boardCounts are the pills' numbers without a tag filter: all cards, working, waiting on the owner, blocked.
type boardCounts struct{ all, working, waiting, blocked int }

// boardFilter puts the cards' tags, the tag row and the pills on the board. It returns the cards the tag filter leaves and whether the scope keeps one of them. With a tag chosen the pills
// count the cards that have it; "agents working" stays the whole project's.
func (w *W) boardFilter(r *http.Request, u *core.User, p *projectRow, vm *boardVM, all []cardVM, n boardCounts) ([]cardVM, func(cardVM) bool, error) {
	ids := make([]int64, len(all))
	for i := range all {
		ids[i] = all[i].id
	}
	tagsOf, err := store.TagsOf(r.Context(), w.DB, ids)
	if err != nil {
		return nil, nil, err
	}
	names, err := store.ProjectTags(r.Context(), w.DB, p.ID)
	if err != nil {
		return nil, nil, err
	}
	var chosen int64
	for _, t := range names {
		if strconv.FormatInt(t.ID, 10) == vm.Tag {
			chosen = t.ID
		}
	}
	scope := vm.Scope
	keep := func(c cardVM) bool {
		switch scope {
		case "working":
			return c.Live
		case "waiting":
			return c.ActHref != ""
		case "blocked":
			return c.Blocked
		}
		return true
	}
	var inScope [][]store.Tag
	for i := range all {
		all[i].Tags = tagChips(tagsOf[all[i].id], p.Slug, scope)
		if keep(all[i]) {
			inScope = append(inScope, tagsOf[all[i].id])
		}
	}
	vm.Tags = boardTagRow(names, inScope, chosen, p.Slug, scope)
	vm.Here = boardHref(p.Slug, scope, vm.Tag)
	vm.Working = n.working
	tagged := all
	if vm.Tag != "" {
		if chosen == 0 {
			vm.Tags.Gone = boardHref(p.Slug, scope, "")
		}
		tagged, n = nil, boardCounts{}
		for _, c := range all {
			if !slices.ContainsFunc(tagsOf[c.id], func(t store.Tag) bool { return t.ID == chosen }) {
				continue
			}
			tagged = append(tagged, c)
			n.all++
			if c.Live {
				n.working++
			}
			if c.ActHref != "" {
				n.waiting++
			}
			if c.Blocked {
				n.blocked++
			}
		}
	}
	add := func(key, label string, count int, on bool) {
		vm.Pills = append(vm.Pills, pill{key, label, boardHref(p.Slug, key, vm.Tag), count, on})
	}
	add("all", "All", n.all, scope == "all" || scope == "")
	add("working", "Working", n.working, scope == "working")
	if u.CanDecide() {
		add("waiting", "Waiting on me", n.waiting, scope == "waiting")
	}
	add("blocked", "Blocked", n.blocked, scope == "blocked")
	return tagged, keep, nil
}

// cardTagsVM is what the card page shows of tags.
type cardTagsVM struct {
	Tags     []tagChip // the card's tags, each linking to the board filtered by it
	TagOffer []string  // the project's other tag names, offered while typing
	CanTag   bool

	Checks       []checksVM                    // the card's Checks steps it has reached (card_checks.go)
	CritChecks   map[string][]store.CheckGrade // by criterion id: each check's grade where they differ
	ChecksUnread bool
}

// criteriaAndTags reads the card's criteria, and its tags and waits into the page.
func (w *W) criteriaAndTags(r *http.Request, u *core.User, cp *cardPage) ([]store.Criterion, error) {
	if err := w.cardTagData(r, u, cp); err != nil {
		return nil, err
	}
	waits, err := store.Waits(r.Context(), w.DB, 0, cp.cardID)
	if err != nil {
		return nil, err
	}
	cp.After = after(waits[cp.cardID])
	return store.Criteria(r.Context(), w.DB, cp.cardID)
}

// The tags' part of the live fingerprints: the board's ($1 is the project) and the card panel's (c is the card).
const (
	boardTagsPrint = `(SELECT coalesce(string_agg(ct.card_id||':'||t.id||':'||t.name, ',' ORDER BY ct.card_id, t.id),'') FROM ao.card_tags ct JOIN ao.tags t ON t.id=ct.tag_id WHERE t.project_id=$1)`
	// the waits' part (PAR-225): a wait set or removed, and its named card getting Done or coming back
	boardWaitsPrint = `(SELECT coalesce(string_agg(w.card_id||':'||w.after_id||':'||a.state, ',' ORDER BY w.card_id, w.after_id),'') FROM ao.card_waits w JOIN ao.cards a ON a.id=w.after_id WHERE w.project_id=$1)`
	cardWaitsPrint  = `(SELECT coalesce(string_agg(w.after_id||':'||a.state, ',' ORDER BY w.after_id),'') FROM ao.card_waits w JOIN ao.cards a ON a.id=w.after_id WHERE w.card_id=c.id)`
	cardTagsPrint   = `(SELECT coalesce(string_agg(t.id||':'||t.name||':'||(EXISTS (SELECT 1 FROM ao.card_tags ct WHERE ct.card_id=c.id AND ct.tag_id=t.id))::text, ',' ORDER BY t.id),'') FROM ao.tags t WHERE t.project_id=c.project_id)`
)

// cardTagData reads the card's tags and the names it could still take.
func (w *W) cardTagData(r *http.Request, u *core.User, cp *cardPage) error {
	on, err := store.TagsOf(r.Context(), w.DB, []int64{cp.cardID})
	if err != nil {
		return err
	}
	var project int64
	if err := w.DB.QueryRow(r.Context(), `SELECT project_id FROM ao.cards WHERE id=$1`, cp.cardID).Scan(&project); err != nil {
		return err
	}
	all, err := store.ProjectTags(r.Context(), w.DB, project)
	if err != nil {
		return err
	}
	cp.Tags, cp.CanTag = tagChips(on[cp.cardID], cp.Slug, ""), u.MoveRole() != ""
	cp.TagOffer = store.TagNames(slices.DeleteFunc(all, func(t store.Tag) bool { return slices.Contains(on[cp.cardID], t) }))
	return nil
}

// cardTags is the card page's tag write: add one name, or remove one tag.
func (w *W) cardTags(wr http.ResponseWriter, r *http.Request, u *core.User) {
	if u.MoveRole() == "" {
		http.Error(wr, "you may not edit cards", 403)
		return
	}
	r.ParseForm()
	key := r.PathValue("key")
	remove, _ := strconv.ParseInt(r.PostForm.Get("remove"), 10, 64)
	var err error
	for _, name := range typedTags([]string{r.PostForm.Get("add")}) {
		if err = w.Cards.ChangeTags(r.Context(), key, name, 0, contract.ActorID(u.ID)); err != nil {
			break
		}
	}
	if err == nil && remove != 0 {
		err = w.Cards.ChangeTags(r.Context(), key, "", remove, contract.ActorID(u.ID))
	}
	w.afterAction(wr, r, u, key, err, "")
}
