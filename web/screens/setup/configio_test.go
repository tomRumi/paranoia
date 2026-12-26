package setup_test

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/skills"
)

// download posts the export as c and returns the status, the content type and the body.
func (s *site) download(c *http.Client) (int, string, []byte) {
	req, _ := http.NewRequest("POST", s.srv.URL+"/settings/config/export", nil)
	req.Header.Set("Origin", s.srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), b
}

// upload posts bundle to the import's preview as c.
func (s *site) upload(c *http.Client, bundle []byte) (int, string) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("bundle", "config.tar.gz")
	fw.Write(bundle)
	mw.Close()
	req, _ := http.NewRequest("POST", s.srv.URL+"/settings/config/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", s.srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

var tokenRe = regexp.MustCompile(`name="token" value="([0-9a-f]+)"`)

// Config export and import are the owner's: anyone else is refused, and nothing is exported, previewed, imported or written in the history.
func TestConfigExportAndImportAreTheOwnersOnly(t *testing.T) {
	s := newSite(t)
	guest := s.client("guest")
	if code, _, body := s.download(guest); code != 403 || bytes.Contains(body, []byte("settings.json")) {
		t.Errorf("a member's export: %d, %d bytes", code, len(body))
	}
	_, _, bundle := s.download(s.client("boss"))
	if code, body := s.upload(guest, bundle); code != 403 || tokenRe.MatchString(body) {
		t.Errorf("a member's import preview: %d", code)
	}
	if code, _ := s.post(guest, "/settings/config/import/confirm", map[string][]string{"token": {"00"}}); code != 403 {
		t.Errorf("a member's import confirm: %d", code)
	}
	if code, _ := s.post(guest, "/settings/config/repo", map[string][]string{"repo": {t.TempDir()}}); code != 403 {
		t.Errorf("a member's config repository: %d", code)
	}
	if n := s.count(`SELECT count(*) FROM ao.history h JOIN ao.users u ON u.id=h.actor_id WHERE u.login='guest' AND h.action LIKE 'config.%'`); n != 0 {
		t.Errorf("%d history rows for a refused member", n)
	}
}

// The download holds exactly the files of `ao config export` (configexport.Files), and with a config repository set the same files are committed there by ao-export; the page
// says when and which commit.
func TestConfigExportDownloadIsTheCommandsFilesAndIsCommitted(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	code, ctype, bundle := s.download(boss)
	if code != 200 || ctype != "application/gzip" {
		t.Fatalf("export: %d %s %s", code, ctype, bundle)
	}
	got, err := configexport.Unpack(bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][]byte
	if st := skills.FromEnv(); st != nil {
		want, err = configexport.Files(context.Background(), s.pool, st.Repo, st.Head)
	} else {
		want, err = configexport.Files(context.Background(), s.pool, "", nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the download is not the command's files: %d files, want %d", len(got), len(want))
	}

	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	os.WriteFile(filepath.Join(repo, "README"), []byte("the owner's own file\n"), 0o644)
	script, _ := filepath.Abs("../../../ops/config/commit.sh")
	t.Setenv("AO_CONFIG_SCRIPT", script)
	if code, body := s.post(boss, "/settings/config/repo", map[string][]string{"repo": {repo}}); code != 303 {
		t.Fatalf("config repository: %d %s", code, body)
	}
	if code, _, _ := s.download(boss); code != 200 {
		t.Fatalf("export with a repository: %d", code)
	}
	log, err := exec.Command("git", "-C", repo, "log", "--format=%H %an %s").Output()
	if err != nil || !strings.Contains(string(log), " ao-export config export from Paranoia") {
		t.Fatalf("the repository's log: %q %v", log, err)
	}
	head := strings.Fields(string(log))[0]
	if files, _ := configexport.Read(repo); !reflect.DeepEqual(files, want) {
		t.Errorf("the repository holds %d files, not the export's %d", len(files), len(want))
	}
	if tracked, _ := exec.Command("git", "-C", repo, "ls-files", "README").Output(); len(tracked) != 0 {
		t.Error("the export committed the owner's own README")
	}
	_, page := s.get(boss, "/settings/config")
	if !strings.Contains(page, head[:12]) || !strings.Contains(page, repo) {
		t.Errorf("the page does not say the commit %s in %s", head[:12], repo)
	}
}

// Import shows first what it would add and what is here already, and writes nothing; the confirm imports that same upload, adding only; the same export again adds nothing.
func TestConfigImportPreviewWritesNothingAndConfirmOnlyAdds(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, _, bundle := s.download(boss)
	files, err := configexport.Unpack(bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	files["workflows/copied.json"] = files["workflows/skeleton.json"] // a template this box does not have
	if bundle, err = configexport.Pack(files); err != nil {
		t.Fatal(err)
	}
	const copied = `SELECT count(*) FROM ao.workflows WHERE slug='copied'`
	imported := `SELECT count(*) FROM ao.history WHERE action='config.imported'`

	code, page := s.upload(boss, bundle)
	if code != 200 || !strings.Contains(page, `data-add="workflow template copied"`) || !strings.Contains(page, `data-left="workflow template skeleton"`) || !strings.Contains(page, "Import only adds.") {
		t.Fatalf("preview: %d %s", code, page)
	}
	if n := s.count(copied); n != 0 {
		t.Fatalf("the preview wrote the template (%d rows)", n)
	}
	if n := s.count(imported); n != 0 {
		t.Fatalf("the preview wrote %d import rows in the history", n)
	}
	tok := tokenRe.FindStringSubmatch(page)[1]
	if code, page := s.post(boss, "/settings/config/import/confirm", map[string][]string{"token": {tok}}); code != 200 || !strings.Contains(page, `id="config-imported"`) {
		t.Fatalf("confirm: %d %s", code, page)
	}
	if s.count(copied) != 1 || s.count(imported) != 1 {
		t.Fatalf("after the confirm: %d templates copied, %d history rows", s.count(copied), s.count(imported))
	}
	if code, _ := s.post(boss, "/settings/config/import/confirm", map[string][]string{"token": {tok}}); code != 409 {
		t.Errorf("a preview confirmed twice: %d", code)
	}

	_, page = s.upload(boss, bundle)
	if !strings.Contains(page, "Nothing: this box has everything in the export already.") || !strings.Contains(page, `data-left="workflow template copied"`) {
		t.Fatalf("the second preview: %s", page)
	}
	if _, page := s.post(boss, "/settings/config/import/confirm", map[string][]string{"token": {tokenRe.FindStringSubmatch(page)[1]}}); !strings.Contains(page, ": 0 added,") {
		t.Errorf("the second import added something: %s", page)
	}
}

// m1 restore drill: an export whose workflow asks for an evidence kind retired since is imported as it is, and the preview and the Imported bar say which, as the CLI does.
func TestConfigImportSaysWhichWorkflowKeepsARetiredKind(t *testing.T) {
	s := newSite(t)
	boss := s.client("boss")
	_, _, bundle := s.download(boss)
	files, err := configexport.Unpack(bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	var src []byte
	for _, n := range []string{"workflows/software.json", "workflows/software-full.json"} {
		if f, ok := files[n]; ok && regexp.MustCompile(`"kind": *"(report|screenshot|diff)"`).Match(f) {
			src = f
			break
		}
	}
	if src == nil {
		t.Fatal("the export holds no template with gate evidence")
	}
	files["workflows/aged.json"] = regexp.MustCompile(`"kind": *"(report|screenshot|diff)"`).ReplaceAll(src, []byte(`"kind": "live_fact"`))
	// and one with a step id a save refuses today
	files["workflows/oddid.json"] = bytes.ReplaceAll(src, []byte(`"n3"`), []byte(`"n_3"`))
	if bundle, err = configexport.Pack(files); err != nil {
		t.Fatal(err)
	}
	code, page := s.upload(boss, bundle)
	if code != 200 || !strings.Contains(page, `data-retired="workflow oddid"`) || !strings.Contains(page, "may hold only small letters, digits and hyphens") || !strings.Contains(page, `data-retired="workflow aged"`) {
		t.Fatalf("the preview does not name the workflow with a retired kind: %d %s", code, page)
	}
	code, page = s.post(boss, "/settings/config/import/confirm", map[string][]string{"token": {tokenRe.FindStringSubmatch(page)[1]}})
	if code != 200 || !strings.Contains(page, `data-retired="workflow aged"`) || !strings.Contains(page, "this gate cannot pass until Update from template replaces it") ||
		!strings.Contains(page, `data-retired="workflow oddid"`) || !strings.Contains(page, "may hold only small letters, digits and hyphens") {
		t.Fatalf("the Imported bar does not name it: %d %s", code, page)
	}
	if n := s.count(`SELECT count(*) FROM ao.workflows WHERE slug IN ('aged','oddid')`); n != 2 {
		t.Fatalf("the workflows were not imported (%d)", n)
	}
}
