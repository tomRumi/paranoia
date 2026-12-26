package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/web/core"
)

// The deciding run reads the old text of a note that is replaced: a run may only replace its own unverified one, and a namespace has more notes than one page.
func TestTheNotesOfADecisionAreReadOfEveryStatusAndPage(t *testing.T) {
	var notes []memory.Note
	for i := range memory.ListMax + 1 {
		notes = append(notes, memory.Note{Short: fmt.Sprint("a", i), Status: "active"})
	}
	notes = append(notes, memory.Note{Short: "mine", Status: "unverified", Text: "the old text"})
	sock := filepath.Join(t.TempDir(), "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Args struct {
				Status        string
				Limit, Offset int
			}
		}
		json.NewDecoder(r.Body).Decode(&in)
		var match []memory.Note
		for _, n := range notes {
			if in.Args.Status == "" || n.Status == in.Args.Status {
				match = append(match, n)
			}
		}
		page := match[min(in.Args.Offset, len(match)):]
		page = page[:min(in.Args.Limit, len(page))]
		json.NewEncoder(w).Encode(memory.Listing{Total: len(match), Notes: page})
	})}
	go srv.Serve(ln)
	defer srv.Close()
	got, err := memoryNotesLoop(core.Env{}, broker.AdminClient{Sock: sock}, nil, nil).Notes(context.Background(), "ao-p-ao")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(notes) || got[len(got)-1].Text != "the old text" {
		t.Errorf("read %d of %d notes", len(got), len(notes))
	}
}
