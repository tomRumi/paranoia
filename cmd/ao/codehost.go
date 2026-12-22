package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
)

// codehostCmd: `ao codehost register <name> --module M --url U [--bundled] --token-in-vault` and `ao codehost list` (design v3 M3 §5.3). register is the product install's
// step for the Forgejo it set up on this box (ops/install.sh with AO_FORGEJO=yes): root has already written the bot's token to the host's vault entry
// (<AO_BAO_MOUNT>/codehosts/<name>, field token), so the value never passes through the app; this declares the host and its token's credential through the same service the
// Code hosts page uses, in the name of the system actor, and runs the host's check through the broker. Run again, a host that has its token is kept. Without
// --token-in-vault it refuses: a token is typed on the page (Integrations, Code hosts), never on a command line.
func codehostCmd(ctx context.Context, args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, "usage: ao codehost register <name> --module <module> --url <address> [--bundled] --token-in-vault | ao codehost list   (AO_DSN, AO_ADMIN_SOCK, AO_BAO_MOUNT)")
		return 2
	}
	if len(args) < 1 {
		return usage()
	}
	pool, err := store.Open(ctx, os.Getenv("AO_DSN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	defer pool.Close()
	adm := broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	svc := &integrations.CodeHosts{UoW: store.UnitOfWork{DB: pool}, Broker: broker.CodeHostBroker{C: adm}, Vault: broker.CredentialVault{C: adm}, GlobalMount: envOr("AO_BAO_MOUNT", "agent_orchestrator")}
	switch args[0] {
	case "list":
		hs, err := svc.List(ctx)
		if err != nil {
			fmt.Fprintln(os.Stderr, "codehost:", err)
			return 1
		}
		for _, h := range hs {
			tok := "no bot token"
			if h.Token != nil {
				tok = "token " + h.Token.Name
			}
			check := "not checked"
			if !h.LastCheck.At.IsZero() {
				check = map[bool]string{true: "ok", false: "FAILED"}[h.LastCheck.OK] + ": " + h.LastCheck.Text
			}
			fmt.Printf("%s\t%s\t%s\t%s\tbot %s\t%s\n", h.Name, h.Module, h.APIURL, tok, h.Bot, check)
		}
		return 0
	case "register":
	default:
		return usage()
	}
	if len(args) < 2 || strings.HasPrefix(args[1], "-") {
		return usage()
	}
	name := args[1]
	fs := flag.NewFlagSet("codehost register", flag.ContinueOnError)
	module := fs.String("module", "", "the installed code host module")
	addr := fs.String("url", "", "the host's address")
	bundled := fs.Bool("bundled", false, "the Forgejo the product install set up on this box")
	inVault := fs.Bool("token-in-vault", false, "the bot token is already at <mount>/codehosts/<name>#token")
	if err := fs.Parse(args[2:]); err != nil || fs.NArg() != 0 || *module == "" || *addr == "" {
		return usage()
	}
	if !*inVault {
		fmt.Fprintln(os.Stderr, "codehost: a token is never given on a command line; write it to the host's vault entry and pass --token-in-vault, or register the host on Integrations, Code hosts")
		return 2
	}
	var actor int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&actor); err != nil {
		fmt.Fprintln(os.Stderr, "codehost: no system actor (seed first):", err)
		return 1
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	got, err := svc.Register(cctx, actor, integrations.Registration{Module: *module, Name: name, URL: *addr, Bundled: *bundled, TokenInVault: true})
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	c := got.Check
	if c.At.IsZero() { // kept: registered before with its token
		fmt.Printf("codehost: %s is registered (module %s, %s); kept\n", got.Host.Name, got.Host.Module, got.Host.APIURL)
		return 0
	}
	fmt.Printf("codehost: %s registered (module %s, %s); check %s: %s\n", got.Host.Name, got.Host.Module, got.Host.APIURL, map[bool]string{true: "ok", false: "FAILED"}[c.OK], c.Text)
	if !c.OK {
		return 1
	}
	return 0
}
