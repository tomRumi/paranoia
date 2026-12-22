# web: how a screen plugs into the shell

`web/core` is the shell (auth, layout, nav, static files). Each area of the app is a package under `web/screens/<name>` with a `Register`.
A screen adds files in its own package and touches nothing shared. The API is in `web/core/extend.go`.

## Register and Env
- `cmd/ao/serve.go` builds one `core.Env` in `startEngine` and passes it to health, chat and workflows (already registered as stubs: `Register(e core.Env)`), so their branches do not edit serve.go.
- `core.Env` fields: `Core *Server`, `DB *pgxpool.Pool`, `Eng any` (an `engine.Engine`), `Admin any` (a `broker.AdminClient`), `Mem any` (has `MemoryCall`, as `web/screens/memory.Caller`), `Cards any` (a `*store.Cards`), `RunDir string`, `Files string` (artifacts dir), `Redact core.Redactor`, `Probes any` (a `ready.Probes`), `Squid string` (the egress proxy's container, `""` when none is configured).
  web/core may import only what `ci/imports.txt` allows it, so the parts from other packages are `any`: assert the type named, e.g. `eng := e.Eng.(engine.Engine)`, and add that import to your package's line in `ci/imports.txt`.
  A field the instance has but Env lacks goes into Env (shared, one line in serve.go), not into a branch's own Register call.
- Routes go on `Core.Mux`, wrapped in `Core.Auth(page, handler)`: `page=true` for pages (redirect to /login), `false` for posts and htmx answers (401).
- Pages render with `Core.Render(w, r, u, status, core.Page{...})`; the shell picks the sidebar item to highlight from the request path (`navOn`, the longest of the items' `Paths` the path is at or under); a screen does not name it.
- Everything is registered in `Register`. `Core.Handler()` seals it: `Live`, `AddSection` and `Stylesheet` panic after it.

## Nav item
The sidebar order is the mockup's, fixed in `navOrder`. An item is a grey label until its screen calls, in Register:

    e.Core.Live("health", "/health")

An unknown key, or a second `Live` for the same key, panics at start. Do not register a route that only says "not built yet"; leave the item a label until the screen lands.

## Section on a shared page
    e.Core.AddSection(core.SectionDef{Slot: core.SlotCardSide, Order: 30, Name: "cross-check",
        Draw:        func(ctx context.Context, u *core.User, key string) (template.HTML, error) { ... },
        Fingerprint: func(ctx context.Context, key string) (string, error) { ... }, // optional
    })

| Slot | Page and place | key | Redraw |
|---|---|---|---|
| `SlotCardSide` (`card`) | card page side panel, after Execution log | card key, `DEMO-3` | live, with the side panel (below) |
| `SlotCardMain` (`card-main`) | card page main column, after notes and attachments, before Activity | card key | page load only |
| `SlotRun` (`run`) | run page, after Tool calls | run id, `42` | page load only |
| `SlotHealth` (`health`) | status page; the health screen calls `Core.Sections(ctx, core.SlotHealth, u, "")` after its own tiles | `""` | as the health screen decides |

- Sections draw in ascending `Order`. One order number per slot: a second section with the same (slot, order) panics at start. `Name` and `Draw` are required.
- `Draw` gets the signed-in user (`u.CanDecide()`, `u.MoveRole()` for what to offer) and returns finished HTML: escape what you put in; use the app.css components, e.g. `<div class="sec"><h3>..</h3>..</div>` in the side panel, `<div class="box">` elsewhere.
- Each `Draw` (and each `Fingerprint`) runs under a context that ends after `core.SectionTimeout` (2s): pass `ctx` to every query.
- A failure (an error, a panic, the timeout) is logged with slot, name, key and error, plus the stack for a panic. The user sees one warning line in its place, `could not load <Name>; logged`, never the error text. The page still renders.
- Live redraw: the card page's side panel is re-sent over SSE when the card changes (`?cardpanel=` in `web/screens/work/events.go`). It also folds in every `SlotCardSide` section's `Fingerprint` (checked once a second per open card page), so a section whose own data changes redraws too. Return a short string that changes with your data (an `md5` from one cheap query). Without a fingerprint, the section redraws only when the card does. `SlotCardMain` and `SlotRun` sections draw with the page only and are not recomputed on panel redraws: reload to see new data. A main-column section that must be live has to bring its own htmx channel.
- The SSE payload is sent on one line: `oneLine` in events.go turns every newline of the redrawn panel into a space. So a side section must not rely on newlines in its HTML (inside `<pre>`, or `white-space:pre` text); use `<br>` or separate elements.
- Sections run on every page view, and side-panel fingerprints once a second per viewer: keep each to one or two cheap queries.

Order numbers in use: `SlotCardSide` 30 (Deputy-owner check, web/screens/chat). Suggested: A (visibility) 10-29, B (deputy-owner) 30-49, C 50-69.

## Badge on a board card
    e.Core.AddBadges("deputy-check", func(ctx context.Context, project string) (map[string][]core.Badge, error) { ... }) // card key -> chips

The board (web/screens/work/board.go) asks every source once per draw, for the whole project (one query), and adds each badge as a chip on its card. `Class` is a chip class (`bad`, `high`, or a screen's own, prefixed). A source that fails or runs past `SectionTimeout` is logged and left out; the board still draws.

## CSS
`app.css` holds the shared tokens and components. It already carries every rule of the mockup's stylesheet (`docs/factory-app-mockups/index.html`, checked rule by rule on 2026-11-12), so nothing a screen of the mockup uses is missing from it: tiles, tables, kv rows, pills, chat bubbles, jobs, dialogs, and the canvas.
The canvas rules (`/* canvas */` block: `.wf .pal .cvw .cv .layer .edges .edge .elbl .ehit .nd .pt .pl .cv-ctl .vres .insp .radio`, and their mobile rules) are used by the workflow designer only. They belong to branch C: C may move them into `workflows.css` or change them; no other screen uses them.
For a warning in a section use the shared pill, `<span class="spill warn">..</span>` (the section failure line does).
A screen's own rules go in its package:

    //go:embed workflows.css
    var css []byte
    ... e.Core.Stylesheet("workflows", css)

It is served at `/static/screens/workflows.css` and linked on every shell page after app.css, so prefix its classes with the screen's name.

## Migrations
Each branch numbers its new migrations in its own range: A (v1-a-visibility) `0100-0199`, B (v1-b-deputy) `0200-0299`, C (v1-c-workflows) `0300-0399`. At merge, before it lands on main, a branch renames its files to the next free numbers after main's highest (today `0018`), in their order.
How gaps behave (`pkg/store/store.go`): `Known` sorts files by their number; `Migrate` applies, in order, only the files numbered above the database's version (`ao.schema_version`), and refuses a database newer than the binary; `CheckCompatible` lets `serve` start only when the database is exactly at the binary's highest number.
So a gap is fine, but a file numbered at or below the database's version is skipped without a word: a database at `0100` never applies a later `0019`. Renumbering at merge therefore strands a branch's database. Branch databases are throwaway test databases, never deployed before merge: drop and re-create them after a rebase, never migrate one forward across a renumbering.

## Owners (v1)
| Package | Branch |
|---|---|
| `web/screens/health`, the egress parts of `web/screens/runs` (via `SlotRun`), product evidence via `SlotCardMain` | v1-a-visibility |
| `web/screens/chat`, `pkg/deputy` (its own choice), alerts via `SlotHealth`, cross-check via `SlotCardSide` | v1-b-deputy |
| `web/screens/workflows` | v1-c-workflows |
| `web/core`, `web/static/app.css` | shared: change only what all screens need, and say so in the merge |

## Look: Bootstrap and the CSS order
The shell uses Bootstrap 5.3 (vendored in `web/static`, no build): the sidebar is an offcanvas, the header trail a breadcrumb, the counts badges. Pages load `bootstrap.min.css`, `theme.css` (Bootstrap's variables mapped to app.css's tokens, and the reboot put back for old pages), `shell.css`, the screens' sheets, then `app.css` last, so old page markup keeps its look until its page is converted. Bootstrap's grid `.row` is not usable while app.css's own `.row` exists. An overlay opened from the drawer is closed by `app.js` (one rule on `#side [hx-target="#ov-root"]`).

Converted pages (Work: Inbox, Board, Decisions and the card page's buttons and notices, Chat; Runs; Agents; Health; Alerts) use Bootstrap's own markup: lists are `table`s with status `badge`s, a card is a `card`, a notice an `alert`, a filter `nav-pills`, a form `form-control` and `form-select`, and the explanation that would crowd a page is `{{help "..."}}` (a `?` popover, started in app.js). A page keeps at most one line of intro. A destructive action sits in a `⋯` dropdown and opens a confirm modal (the run page's Cancel). The classes the journeys and the browser tests select by stay on their elements: `.spill`, `.refuse`, `.okbar`, and on the board `.cd`, `.bcol`, `.zone`, `.ti`, `.ds`, `.decide` (the drag and drop script reads them; the kanban layout is app.css's, Bootstrap has none). `theme.css` maps `.btn-primary` (near black), `.btn-outline-secondary`, `.card`, `.table`, `.nav-pills` and `.alert` onto the app.css tokens; `.btn-sm` is the old 28 px button.
