package configexport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"agent_orchestrator/pkg/configexport"
)

// A project's live targets travel with it: projects/<slug>/targets.json names each by its name, its server (by name) and whether agents may change it; the import makes them on the new
// box, after the servers. A removed target and a project with none have no entry.
func TestTargetsTravelWithTheProject(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	for _, s := range []string{
		`INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id) SELECT p.id,'live-site',true,m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='notes'`,
		`INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id,removed_at) SELECT p.id,'gone',false,m.id,now() FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='notes'`,
	} {
		if _, err := src.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	files, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Targets []map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(files["projects/demo/targets.json"], &got); err != nil || len(got.Targets) != 1 || got.Targets[0]["name"] != "live-site" || got.Targets[0]["server"] != "notes" || got.Targets[0]["may_change"] != true {
		t.Fatalf("projects/demo/targets.json: %s (%v)", files["projects/demo/targets.json"], err)
	}
	for p := range files {
		if p != "projects/demo/targets.json" && len(p) > 21 && p[len(p)-12:] == "targets.json" {
			t.Errorf("a project with no target has %s", p)
		}
	}
	fresh := open(t)
	restore(t, fresh, files, "../../seed")
	var names []string
	rows, err := fresh.Query(ctx, `SELECT t.name||'/'||m.name||'/'||t.may_change FROM ao.project_targets t JOIN ao.mcp_servers m ON m.id=t.tool_server_id JOIN ao.projects p ON p.id=t.project_id WHERE p.slug='demo' AND t.removed_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	if !reflect.DeepEqual(names, []string{"live-site/notes/true"}) {
		t.Fatalf("the import made %v", names)
	}
}

// A1.2: every path the export emits is one it owns, so the files of a project with a live target can be packed, unpacked and written to a directory. Write refuses a file it does not own
// before it removes or writes anything (it once removed the stale files first and then stopped half way).
func TestEveryExportedPathIsOwnedAndWritable(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	if _, err := src.Exec(ctx, `INSERT INTO ao.project_targets(project_id,name,may_change,tool_server_id) SELECT p.id,'live-site',true,m.id FROM ao.projects p, ao.mcp_servers m WHERE p.slug='demo' AND m.name='notes'`); err != nil {
		t.Fatal(err)
	}
	files, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	for p := range files {
		if !configexport.Owned(p) {
			t.Errorf("the export emits %s, which it does not own", p)
		}
	}
	packed, err := configexport.Pack(files)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	back, err := configexport.Unpack(bytes.NewReader(packed))
	if err != nil || !reflect.DeepEqual(back, files) {
		t.Fatalf("Unpack: %v (equal %v)", err, reflect.DeepEqual(back, files))
	}
	dir := t.TempDir()
	if _, err := configexport.Write(dir, files); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

func TestWriteRefusesBeforeItTouchesTheDirectory(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, "agents", "gone.json")
	os.MkdirAll(filepath.Dir(stale), 0o755)
	os.WriteFile(stale, []byte("x"), 0o644)
	_, err := configexport.Write(dir, map[string][]byte{"agents/new.json": []byte("{}\n"), "projects/demo/other.json": []byte("{}\n")})
	if err == nil {
		t.Fatal("Write accepted a path it does not own")
	}
	if _, err := os.Stat(stale); err != nil {
		t.Errorf("the stale file was removed before the refusal: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents", "new.json")); err == nil {
		t.Error("a file was written before the refusal")
	}
}

// Slice 9B: an OAuth server's authorization URL and scopes are configuration, so they travel; the SSH bounds of the Limits page are known settings.
func TestAnOAuthServersAuthorizationSettingsTravel(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	if _, err := src.Exec(ctx, `UPDATE ao.mcp_servers SET oauth_auth_url='https://provider.example/authorize', oauth_scopes='a b' WHERE name='notes'`); err != nil {
		t.Fatal(err)
	}
	files, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	fresh := open(t)
	restore(t, fresh, files, "../../seed")
	var u, s string
	if err := fresh.QueryRow(ctx, `SELECT oauth_auth_url, oauth_scopes FROM ao.mcp_servers WHERE name='notes'`).Scan(&u, &s); err != nil || u != "https://provider.example/authorize" || s != "a b" {
		t.Fatalf("after the restore: %q %q %v", u, s, err)
	}
}
