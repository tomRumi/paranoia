package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/mcpreg"
	"agent_orchestrator/pkg/store"
)

// mcpCmd: `ao mcp add` registers an HTTP MCP server from a script. It calls the same broker.SaveMCPServer the Setup form calls (M7.0 additions), the holder check included, so a server added here is the one the form shows,
// edits and removes, and the seed leaves it as it is. The change is recorded for the only owner there is (with several owners, use the form).
//
//	ao mcp add --name notes --url http://127.0.0.1:8321/mcp [--tools recall,learn] [--secret NAME | --cred-path P --cred-field F] [--class read] [--all-runs] [--keeps] [--note TEXT]
//	ao mcp remove NAME   the Setup page's Remove (mcpreg.Remove, its refusals included), recorded as the system actor
//
// --cred-path and --cred-field are templates ("{project}" and "{agent}" are filled in per run), --secret the name of one secret for every run; neither: no credential.
func mcpCmd(ctx context.Context, args []string) int {
	if len(args) == 2 && args[0] == "remove" {
		return mcpRemove(ctx, args[1])
	}
	if len(args) < 1 || args[0] != "add" {
		fmt.Fprintln(os.Stderr, "usage: ao mcp add --name N --url U [flags] | ao mcp remove NAME   (AO_DSN; the list is in Setup)")
		return 2
	}
	s, err := parseMcpAdd(args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		return 2
	}
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		return 1
	}
	defer db.Close()
	var owner int64
	var n int
	if err = db.QueryRow(ctx, `SELECT count(*), coalesce(min(id),0) FROM ao.users WHERE role='owner'`).Scan(&n, &owner); err == nil && n != 1 {
		err = fmt.Errorf("there are %d owners; add the server in Setup instead", n)
	}
	if err == nil {
		err = broker.SaveMCPServer(ctx, db, owner, s)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		return 1
	}
	fmt.Println("mcp: registered", s.Name)
	return 0
}

// parseMcpAdd reads the flags of `ao mcp add` into a registration. It checks nothing the registration checks itself (mcpreg Check).
func parseMcpAdd(args []string) (s mcpreg.Server, err error) {
	fs := flag.NewFlagSet("mcp add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	tools := fs.String("tools", "", "the tools a run is shown, comma separated (none: all)")
	fs.StringVar(&s.Name, "name", "", "the name agents see (mcp__<name>__<tool>)")
	fs.StringVar(&s.URL, "url", "", "the MCP endpoint, http:// or https://")
	fs.StringVar(&s.Secret, "secret", "", "the name of one secret every run is given")
	fs.StringVar(&s.CredPath, "cred-path", "", "template of the vault path of a credential per run, e.g. mount/ao-p-{project}")
	fs.StringVar(&s.CredField, "cred-field", "", "template of the vault field, e.g. run.{agent}")
	fs.StringVar(&s.ToolClass, "class", "", "read: the listed tools change nothing, so a read-only run may call them")
	fs.BoolVar(&s.AllRuns, "all-runs", false, "every run that is not a brainstorm gets this server")
	fs.BoolVar(&s.Keeps, "keeps", false, "the server keeps what it is sent for later runs: calls that carry a run's secret are refused")
	fs.StringVar(&s.Note, "note", "", "the line ready.md shows for it")
	if err = fs.Parse(args); err != nil {
		return s, err
	}
	if fs.NArg() > 0 {
		return s, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	for _, t := range strings.Split(*tools, ",") {
		if t = strings.TrimSpace(t); t != "" {
			s.Tools = append(s.Tools, t)
		}
	}
	return s, nil
}

// mcpRemove is Setup's Remove from a script (Task 3: the test projects' own servers go before the projects). The same function, so a server a project slot, an environment or a live
// run still uses is refused in the same words.
func mcpRemove(ctx context.Context, name string) int {
	db, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		return 1
	}
	defer db.Close()
	var sys int64 // the history row says the remove came from here, as `ao project delete` does
	if err := db.QueryRow(ctx, `SELECT id FROM ao.actors WHERE name='system' LIMIT 1`).Scan(&sys); err != nil {
		fmt.Fprintln(os.Stderr, "mcp: no system actor:", err)
		return 1
	}
	if err := mcpreg.Remove(ctx, db, sys, name); err != nil {
		fmt.Fprintln(os.Stderr, "mcp:", err)
		return 1
	}
	fmt.Printf("mcp: %s removed\n", name)
	return 0
}
