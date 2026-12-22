package broker

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/connector"
)

// GET /connectors lists the installed connectors with their manifests, and only those the runner would run.
func TestConnectorsListsTheInstalledWithTheirManifest(t *testing.T) {
	root := t.TempDir()
	os.Chmod(root, 0o755)
	b, err := os.ReadFile("../../seed/connectors/fake/connector")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "fake"), 0o755)
	os.WriteFile(filepath.Join(root, "fake", "connector"), b, 0o755)
	os.MkdirAll(filepath.Join(root, "loose"), 0o755)
	os.WriteFile(filepath.Join(root, "loose", "connector"), b, 0o777)
	os.Chmod(filepath.Join(root, "loose", "connector"), 0o777)
	a := &Admin{Connectors: &connector.Runner{Root: root, WorkRoot: t.TempDir(), TrustUID: os.Getuid()}}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/connectors", nil))
	var got []connector.Offered
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got) != 1 || got[0].Name != "fake" || !got[0].Manifest.Offers("publish") || got[0].Err != "" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec2 := httptest.NewRecorder(); func() int {
		(&Admin{}).Handler().ServeHTTP(rec2, httptest.NewRequest("GET", "/connectors", nil))
		return rec2.Code
	}() != 503 {
		t.Errorf("without connectors configured it says so")
	}
}
