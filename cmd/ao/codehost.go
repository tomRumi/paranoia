package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/broker"
	domainint "agent_orchestrator/pkg/domain/integrations"
	"agent_orchestrator/pkg/service/integrations"
	"agent_orchestrator/pkg/store"
)

// codehostCmd: `ao codehost register <name> --module M --url U [--bundled] --token-in-vault` and `ao codehost list` (design v3 M3 §5.3). register is the product install's
// step for the Forgejo it set up on this box (ops/install.sh with AO_FORGEJO=yes): root has already written the bot's token to the host's vault entry
// (<AO_BAO_MOUNT>/codehosts/<name>, field token), so the value never passes through the app; this declares the host and its token's credential through the same service the
// Code hosts page uses, in the name of the system actor, and runs the host's check through the broker. Run again, a host that has its token is kept. Without
// --token-in-vault it refuses: a token is typed on the page (Integrations, Code hosts), never on a command line.
// `check [<name>]` is the page's "Check now" (all hosts without a name), one line each: "<ok|lacks|unknown|no-token|absent> <name>: <words>"; `token <name>` is its "Change
// the bot token", the token read from stdin (ops/forgejo/bot.sh --renew).
func codehostCmd(ctx context.Context, args []string) int {
	usage := func() int {
		fmt.Fprintln(os.Stderr, "usage: ao codehost register <name> --module <module> --url <address> [--bundled] --token-in-vault | ao codehost list | ao codehost check [<name>] | ao codehost token <name> < token   (AO_DSN, AO_ADMIN_SOCK, AO_BAO_MOUNT)")
		return 2
	}
	if len(args) < 1 {
		return usage()
	}
	var token string
	if args[0] == "token" { // read and judged before anything is opened: what is not a token never reaches the vault
		if len(args) != 2 {
			return usage()
		}
		var ok bool
		if token, ok = readToken(os.Stdin); !ok {
			fmt.Fprintln(os.Stderr, "codehost: what was given on stdin does not have the form of a token; nothing was written")
			return 1
		}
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
		return codehostList(ctx, svc)
	case "check":
		if len(args) > 2 {
			return usage()
		}
		return codehostCheck(ctx, svc, args[1:])
	case "token":
		return codehostToken(ctx, pool, svc, args[1], token)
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
	actor, err := systemActor(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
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

func codehostList(ctx context.Context, svc *integrations.CodeHosts) int {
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
}

func systemActor(ctx context.Context, pool *pgxpool.Pool) (id int64, err error) {
	if err = pool.QueryRow(ctx, `SELECT id FROM ao.actors WHERE kind='system' ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		err = fmt.Errorf("no system actor (seed first): %w", err)
	}
	return id, err
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{20,255}$`)

// readToken reads one token, a last newline aside: an error message or two lines are none.
func readToken(r io.Reader) (string, bool) {
	b, err := io.ReadAll(io.LimitReader(r, 1024))
	t := strings.TrimSuffix(string(b), "\n")
	return t, err == nil && tokenRe.MatchString(t)
}

// The exit codes of check and token, the worst of the hosts looked at: 0 the right is there (or nothing to look at), codeRenewable the bot of the bundled host lacks it,
// codeLacks another token does, codeUnknown it cannot be told; 1 the command failed.
const codeRenewable, codeLacks, codeUnknown = 3, 4, 5

// checkWord is one host's line and exit code. Only the token of Paranoia's own bot on the Forgejo it installed is Paranoia's to replace.
func checkWord(h domainint.CodeHost, c domainint.Check) (word string, code int) {
	switch {
	case c.Lacks == nil:
		return "unknown", codeUnknown
	case len(c.Lacks) == 0:
		return "ok", 0
	case h.Bundled && h.Bot == envOr("FJ_CODEHOST_BOT", "paranoia-bot"):
		return "lacks", codeRenewable
	}
	return "lacks", codeLacks
}

func sayCheck(h domainint.CodeHost, c domainint.Check) int {
	word, code := checkWord(h, c)
	fmt.Printf("%s %s: %s\n", word, h.Name, strings.ReplaceAll(c.Text, "\n", " "))
	return code
}

// codehostToken stores the token read from stdin and says what the check that follows the write found.
func codehostToken(ctx context.Context, pool *pgxpool.Pool, svc *integrations.CodeHosts, name, token string) int {
	actor, err := systemActor(ctx, pool)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	c, err := svc.SetToken(cctx, actor, name, token)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	h, err := svc.Get(cctx, name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	return sayCheck(h, c)
}

func codehostCheck(ctx context.Context, svc *integrations.CodeHosts, names []string) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	hs, err := svc.List(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codehost:", err)
		return 1
	}
	if len(names) == 1 {
		hs = slices.DeleteFunc(hs, func(h domainint.CodeHost) bool { return h.Name != names[0] })
		if len(hs) == 0 {
			fmt.Printf("absent %s: no such code host\n", names[0])
		}
	}
	worst := map[int]int{0: 0, codeUnknown: 1, codeLacks: 2, codeRenewable: 3, 1: 4}
	exit := 0
	for _, h := range hs {
		code := 0
		if h.Token == nil {
			fmt.Printf("no-token %s: no bot token\n", h.Name)
		} else if c, err := svc.Check(ctx, h.Name); err != nil {
			fmt.Fprintf(os.Stderr, "codehost: %s: %v\n", h.Name, err)
			code = 1
		} else if h, err = svc.Get(ctx, h.Name); err != nil { // the check wrote the bot's login to the row
			fmt.Fprintln(os.Stderr, "codehost:", err)
			code = 1
		} else {
			code = sayCheck(h, c)
		}
		if worst[code] > worst[exit] {
			exit = code
		}
	}
	return exit
}
