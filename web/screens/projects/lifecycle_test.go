package projects_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// PurgeStep makes the fake broker a purger too (projects.LiveDeps finds it, as it finds broker.AdminClient's); each step is recorded with the memory calls.
func (f *flaky) PurgeStep(_ context.Context, slug, step string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured = append(f.ensured, "purge/"+slug+"/"+step)
	if step == "repo" {
		return "paranoia/" + slug, nil
	}
	return "purged", nil
}

// The project page's Archive, Unarchive and Delete: the owner's only, from this site; Delete asks for the typed name; an archived project leaves the list for its Archived part
// and comes back as it was; a deleted one is gone, and the list says so. The system project has none of these controls.
func TestTheOwnerArchivesUnarchivesAndDeletesAProjectOnItsPage(t *testing.T) {
	b := &flaky{versions: map[string]int{}, written: map[string]string{}, existing: map[string]string{}}
	_, ts := newSite(t, b)
	owner, guest := login(t, ts, "boss"), login(t, ts, "guest")
	if code, body, _ := send(t, owner, ts, "POST", "/projects/new", form); code != 303 {
		t.Fatalf("create: %d %s", code, body)
	}
	if code, _, _ := send(t, guest, ts, "POST", "/projects/guinea/archive", nil); code != 403 {
		t.Fatalf("a member archived: %d", code)
	}
	req, _ := http.NewRequest("POST", ts.URL+"/projects/guinea/archive", nil)
	req.Header.Set("Origin", "https://elsewhere.example")
	if resp, err := owner.Do(req); err != nil || resp.StatusCode != 403 {
		t.Fatalf("an archive from another site: %v %v", resp, err)
	}
	if code, _, loc := send(t, owner, ts, "POST", "/projects/guinea/archive", nil); code != 303 || !strings.Contains(loc, "life=archived") {
		t.Fatalf("archive: %d %s", code, loc)
	}
	_, page, _ := send(t, owner, ts, "GET", "/projects/guinea", nil)
	_, list, _ := send(t, owner, ts, "GET", "/projects", nil)
	if !strings.Contains(page, `id="archived-bar"`) || !strings.Contains(page, `id="unarchive-project"`) || strings.Contains(list, `data-project="guinea"`) || !strings.Contains(list, `data-archived="guinea"`) {
		t.Fatal("archived: the page must say so and offer Unarchive; the list must move it to Archived")
	}
	if code, _, _ := send(t, owner, ts, "POST", "/projects/guinea/unarchive", nil); code != 303 {
		t.Fatalf("unarchive: %d", code)
	}
	if _, list, _ = send(t, owner, ts, "GET", "/projects", nil); !strings.Contains(list, `data-project="guinea"`) {
		t.Fatal("unarchived, the project is not back in the list")
	}
	if code, body, _ := send(t, owner, ts, "POST", "/projects/guinea/delete", url.Values{"confirm": {"guinee"}}); code != 409 || !strings.Contains(body, `id="life-refusal"`) {
		t.Fatalf("a delete with the wrong name: %d", code)
	}
	if code, _, _ := send(t, guest, ts, "POST", "/projects/guinea/delete", url.Values{"confirm": {"guinea"}}); code != 403 {
		t.Fatalf("a member deleted: %d", code)
	}
	code, _, loc := send(t, owner, ts, "POST", "/projects/guinea/delete", url.Values{"confirm": {"guinea"}})
	if code != 303 || !strings.HasPrefix(loc, "/projects?") {
		t.Fatalf("delete: %d %s", code, loc)
	}
	if _, list, _ = send(t, owner, ts, "GET", loc, nil); !strings.Contains(list, `id="deleted-bar"`) || !strings.Contains(list, "paranoia/guinea") {
		t.Fatal("the list does not say what was deleted")
	}
	if code, _, _ := send(t, owner, ts, "GET", "/projects/guinea", nil); code != 404 {
		t.Fatalf("the deleted project's page: %d", code)
	}
	if !strings.Contains(strings.Join(b.ensured, " "), "purge/guinea/vault") {
		t.Fatalf("the broker was not asked to purge: %v", b.ensured)
	}
	if code, _, _ := send(t, owner, ts, "POST", "/projects/guinea/archive", nil); code != 404 && code != 409 {
		t.Fatalf("archiving a deleted project: %d", code)
	}
	if _, page, _ = send(t, owner, ts, "GET", "/projects/ao", nil); strings.Contains(page, `id="lifecycle"`) {
		t.Fatal("the system project offers archive or delete")
	}
}
