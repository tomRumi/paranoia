package configexport_test

// The SSH server's list of allowed commands travels (PAR-222). Run: testdb go test ./pkg/configexport/ -run AllowedCommands

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"agent_orchestrator/pkg/configexport"
	"agent_orchestrator/pkg/seed"
)

func TestAllowedCommandsTravelWithExportAndImport(t *testing.T) {
	ctx := context.Background()
	src := realistic(t)
	list := []string{"uptime", "tail -n {number} {file under /var/log}"}
	if _, err := src.Exec(ctx, `INSERT INTO ao.mcp_servers(name,transport,url,ssh_commands,rw_secret_ref_id,ro_strategy,auth_scheme)
		SELECT 'hosts','http','builtin://ssh-listed',$1, (SELECT min(id) FROM ao.secret_refs),'gateway_allowlist','ssh_key'`, list); err != nil {
		t.Fatal(err)
	}
	files, err := configexport.Export(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	file := files["mcp/hosts.json"]
	if !bytes.Contains(file, []byte("builtin://ssh-listed")) || !bytes.Contains(file, []byte("tail -n {number}")) {
		t.Fatalf("mcp/hosts.json: %s", file)
	}
	for p, b := range files {
		if strings.HasPrefix(p, "mcp/") && p != "mcp/hosts.json" && bytes.Contains(b, []byte("ssh_commands")) {
			t.Errorf("a server without a list has one in %s", p)
		}
	}
	fresh := open(t)
	restore(t, fresh, files, "../../seed")
	listOf := func() (out []string) {
		if err := fresh.QueryRow(ctx, `SELECT ssh_commands FROM ao.mcp_servers WHERE name='hosts'`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if !slices.Equal(listOf(), list) {
		t.Fatalf("after the import: %q", listOf())
	}

	// a box that has the server keeps its own list, and the outcome names it
	if _, err := fresh.Exec(ctx, `UPDATE ao.mcp_servers SET ssh_commands='{uptime}' WHERE name='hosts'`); err != nil {
		t.Fatal(err)
	}
	out, err := seed.ImportOnto(ctx, fresh, files)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(listOf(), []string{"uptime"}) || !strings.Contains(out.String(), "hosts (here a list of 1, in the file a list of 2)") {
		t.Fatalf("onto a box in use: %q %s", listOf(), out)
	}

	// the listed address without a list is refused, and so is a list on another address
	for _, bad := range [][]byte{
		bytes.Replace(file, []byte(`"ssh_commands"`), []byte(`"probe_"`), 1),
		bytes.Replace(file, []byte("builtin://ssh-listed"), []byte("builtin://ssh"), 1),
	} {
		copied := map[string][]byte{}
		for p, b := range files {
			copied[p] = b
		}
		copied["mcp/hosts.json"] = bad
		if _, err := configexport.Parse(copied); err == nil || !strings.Contains(err.Error(), "hosts.json") {
			t.Fatalf("accepted %s: %v", bad, err)
		}
	}
}
