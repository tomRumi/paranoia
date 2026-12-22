package projects_test

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"

	"agent_orchestrator/pkg/store/dbtest"
)

// siteCheck is the broker's check of a tool server as the service sees it: two tools, recorded as read and write by the test.
type siteCheck struct {
	mu    sync.Mutex
	asked []string
}

func (c *siteCheck) CheckServer(_ context.Context, server, project string) ([]string, string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, server+"@"+project)
	return []string{"get_page", "update_page"}, "", "", nil
}

type noNever struct{}

func (noNever) NeverHit(context.Context, string) (string, bool, error) { return "", false, nil }

func card(page, name string) string {
	const open = `<div class="card mb-3" id="target-`
	i := strings.Index(page, open+name+`"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(page[i+1:], open) // the next card, or the end of the page
	if j < 0 {
		return page[i:]
	}
	return page[i : i+1+j]
}

// The Targets tab: the owner adds a target with its MCP server in one form, the server is checked, the card shows the spec's lines (agents may, reached by, sign-in, restore points); the
// tab is linked from the project page; a name used twice is refused where the owner typed; a member reads and changes nothing.
func TestTheTargetsTabAddsEditsAndShowsATargetAsACard(t *testing.T) {
	pool, ts := newSite(t, nil)
	ctx := context.Background()
	dbtest.NewProject(t, ctx, pool, "shop")
	pool.Exec(ctx, `UPDATE ao.projects SET connector='site-restore' WHERE slug='shop'`) // restore points and publish are the project's connector
	boss, guest := login(t, ts, "boss"), login(t, ts, "guest")
	if _, body, _ := send(t, boss, ts, "GET", "/projects/shop", nil); !strings.Contains(body, `id="p-targets"`) {
		t.Fatal("the project page does not link to its Targets tab")
	}
	code, body, _ := send(t, boss, ts, "GET", "/projects/shop/targets", nil)
	if code != 200 || !strings.Contains(body, `id="targets-empty"`) || !strings.Contains(body, `id="target-add-form"`) || !strings.Contains(body, `id="t-url"`) || !strings.Contains(body, `id="t-may"`) || strings.Contains(body, `name="connector"`) {
		t.Fatalf("the empty tab (%d):\n%s", code, body)
	}
	add := url.Values{"name": {"preview"}, "url": {"https://preview.example.org/mcp"}, "sign_in": {"none"}, "may_change": {"change"}}
	code, _, loc := send(t, boss, ts, "POST", "/projects/shop/targets", add)
	if code != 303 || loc != "/projects/shop/targets?done=added" {
		t.Fatalf("add: %d %s", code, loc)
	}
	// the broker records the tools the server offers at its check, and they are classed on the server's page; here one of each class
	pool.Exec(ctx, `INSERT INTO ao.mcp_tools(server_id, name, class) SELECT id, t.n, t.c FROM ao.mcp_servers, (VALUES ('get_page','read'), ('update_page','write')) t(n,c) WHERE name='shop_preview'`)
	_, body, _ = send(t, boss, ts, "GET", loc, nil)
	c := card(body, "preview")
	for _, want := range []string{`data-target="preview"`, `data-may-change="true"`, `data-badge="mcp"`, "https://preview.example.org/mcp", `data-agents-may>change it`, `data-server-link>shop_preview</a>`,
		"2 tools (1 read, 1 write)", "&#10003; checked", `data-connector>connector site-restore of the project`, `id="target-remove-preview"`, `data-remove-dialog="/integrations/remove?kind=target&amp;name=shop%2Fpreview"`, `id="target-edit-form-preview"`, `id="targets-done"`} {
		if !strings.Contains(c+body[:strings.Index(body, `id="target-preview"`)], want) { // the bar above the cards says "done"
			t.Fatalf("the card lacks %q: %.300s", want, c)
		}
	}
	// a name used twice is refused at the add form, with what was typed kept
	dup := url.Values{"name": {"preview"}, "url": {"https://other.example.org/mcp"}, "sign_in": {"none"}, "may_change": {"read"}}
	code, body, _ = send(t, boss, ts, "POST", "/projects/shop/targets", dup)
	if code != 422 || !strings.Contains(body, `id="target-refusal"`) || !strings.Contains(body, "exists already") || !strings.Contains(body, `value="https://other.example.org/mcp"`) {
		t.Fatalf("the same name twice (%d):\n%s", code, body)
	}
	// edit: read-only, another address; the name changes too
	edit := url.Values{"name": {"stage"}, "url": {"https://stage.example.org/mcp"}, "sign_in": {"none"}, "may_change": {"read"}}
	if code, _, loc = send(t, boss, ts, "POST", "/projects/shop/targets/preview", edit); code != 303 || loc != "/projects/shop/targets?done=saved" {
		t.Fatalf("edit: %d %s", code, loc)
	}
	_, body, _ = send(t, boss, ts, "GET", "/projects/shop/targets", nil)
	if c = card(body, "stage"); !strings.Contains(c, `data-agents-may>only read it`) || !strings.Contains(c, "https://stage.example.org/mcp") || !strings.Contains(c, `data-connector>connector site-restore of the project`) || card(body, "preview") != "" {
		t.Fatalf("the edited card:\n%s", c)
	}
	// Check now
	if code, _, loc = send(t, boss, ts, "POST", "/projects/shop/targets/stage/check", url.Values{}); code != 303 || loc != "/projects/shop/targets?done=checked" {
		t.Fatalf("check: %d %s", code, loc)
	}
	// the Tool servers list is not this page's, but the server is the project's own
	var scope string
	pool.QueryRow(ctx, `SELECT p.slug FROM ao.mcp_servers m JOIN ao.projects p ON p.id=m.project_id WHERE m.name='shop_preview'`).Scan(&scope)
	if scope != "shop" {
		t.Fatalf("the server's scope: %q", scope)
	}
	// a member reads, and changes nothing
	code, body, _ = send(t, guest, ts, "GET", "/projects/shop/targets", nil)
	if code != 200 || !strings.Contains(card(body, "stage"), `data-target="stage"`) || strings.Contains(body, `id="target-add"`) || strings.Contains(body, "target-remove-stage") {
		t.Fatalf("a member's tab (%d):\n%s", code, body)
	}
	for _, p := range []string{"/projects/shop/targets", "/projects/shop/targets/stage", "/projects/shop/targets/stage/check"} {
		if code, _, _ := send(t, guest, ts, "POST", p, add); code != 403 {
			t.Errorf("a member posts %s: %d", p, code)
		}
	}
	if code, _, _ := send(t, boss, ts, "GET", "/projects/nosuch/targets", nil); code != 404 {
		t.Errorf("a project that is not there: %d", code)
	}
}

// A target of a shared tool server has no address or sign-in field (they are the server's, on its Tool servers page) and says so; a project with no connector says "none" of restore points.
func TestATargetOfASharedServerSendsTheOwnerToItsPage(t *testing.T) {
	pool, ts := newSite(t, nil)
	ctx := context.Background()
	dbtest.NewProject(t, ctx, pool, "shop")
	if _, err := pool.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ro_strategy) VALUES ('shared_site','http','https://shared.example.org/mcp','gateway_allowlist')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id) SELECT p.id,'shared',true,m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='shop' AND m.name='shared_site'`); err != nil {
		t.Fatal(err)
	}
	_, body, _ := send(t, login(t, ts, "boss"), ts, "GET", "/projects/shop/targets", nil)
	c := card(body, "shared")
	if !strings.Contains(c, `data-shared-server`) || !strings.Contains(c, `data-shared-note`) || strings.Contains(c, `id="e-shared-url"`) || !strings.Contains(c, `href="/integrations/tools/shared_site"`) || !strings.Contains(c, `<span class="text-body-secondary">none</span>`) {
		t.Fatalf("the card of a shared server: %.1500s", c)
	}
}

// A project with no target can say so: the Targets tab offers "This project works on no target" while it has none (one click, a new version of its environment), shows the choice made with a
// way to undo it, offers it no more once there is a target, and a member neither sees the button nor can post it.
func TestTheTargetsTabHasANoTargetChoice(t *testing.T) {
	pool, ts := newSite(t, nil)
	ctx := context.Background()
	dbtest.NewProject(t, ctx, pool, "shop")
	boss, guest := login(t, ts, "boss"), login(t, ts, "guest")
	_, body, _ := send(t, boss, ts, "GET", "/projects/shop/targets", nil)
	if !strings.Contains(body, `id="no-target-set"`) || strings.Contains(body, `id="no-target-clear"`) {
		t.Fatalf("the empty tab offers no such choice:\n%s", body)
	}
	if code, _, _ := send(t, guest, ts, "POST", "/projects/shop/no-target", url.Values{"none": {"on"}}); code != 403 {
		t.Fatalf("a member: %d", code)
	}
	code, _, loc := send(t, boss, ts, "POST", "/projects/shop/no-target", url.Values{"none": {"on"}})
	if code != 303 || loc != "/projects/shop/targets?done=none" {
		t.Fatalf("set: %d %s", code, loc)
	}
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM ao.env_versions ev JOIN ao.envs e ON e.current_version_id=ev.id JOIN ao.projects p ON p.id=e.project_id WHERE p.slug='shop' AND ev.slots->'target'='"none"'::jsonb`).Scan(&n)
	if n != 1 {
		t.Fatalf("the None answer is not stored (%d)", n)
	}
	_, body, _ = send(t, boss, ts, "GET", "/projects/shop/targets", nil)
	if !strings.Contains(body, `id="no-target-clear"`) || strings.Contains(body, `id="no-target-set"`) {
		t.Fatalf("the choice made is not shown with its undo:\n%s", body)
	}
	if code, _, _ = send(t, boss, ts, "POST", "/projects/shop/no-target", url.Values{}); code != 303 {
		t.Fatalf("clear: %d", code)
	}
	send(t, boss, ts, "POST", "/projects/shop/targets", url.Values{"name": {"preview"}, "url": {"https://preview.example.org/mcp"}, "sign_in": {"none"}, "may_change": {"change"}})
	_, body, _ = send(t, boss, ts, "GET", "/projects/shop/targets", nil)
	if strings.Contains(body, `id="no-target-set"`) {
		t.Fatal("a project with a target is offered the no-target choice")
	}
}
