// Command ao-broker is the broker's own binary (design 2.3): it is built from the broker's import closure only, so the fence covers exactly what it runs (ci/gates/fence-covers-broker.sh).
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agent_orchestrator/cmd/internal/start"
	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/connector"
	"agent_orchestrator/pkg/memory"
	"agent_orchestrator/pkg/secrets"
)

// run runs the broker: one process, its own Unix user, the only holder of vault credentials (design 2.3). Configuration is addresses and file names, no secret:
//
//	AO_DSN            database (peer auth as ao_broker in prod)
//	AO_ADMIN_SOCK     path of the admin socket the app talks to
//	AO_BAO_ADDR       OpenBao address (default http://127.0.0.1:8200); empty AO_BAO_DIR = no vault
//	AO_MEMORY_URL     the memory service's address (hms, http://127.0.0.1:8766; its MCP endpoint is <address>/mcp): it switches the memory calls on. AO_MEMORY_TOKENS_DIR is hms's token
//	                  directory, which this process writes (default /srv/ao_broker/hms-tokens, ops/memory/install.sh; a CI instance gives its own)
//	AO_HMS_CURATE_SOCK the socket of the memory service's curation (ops/memory/install.sh); empty = the daily curation fails with words
//	AO_CONNECTOR_DIR  where the projects' connectors are installed (<dir>/<connector name>/connector, root-owned: ops/install-connectors.sh); empty = connector calls are refused. AO_CONNECTOR_WORK is
//	                  their working directory root (default <dir>/../connector-work), AO_CONNECTOR_UID the owner the connectors must have (default 0, root; a CI instance runs as its own user),
//	                  (how long one call may take is the project's own `timeout_seconds` in its connector_config, pkg/connlimit; no setting here)
//	AO_WEBHOOK_ADDR   host:port the code host delivers its webhooks to (broker.Webhook, path broker.WebhookPath; loopback beside Forgejo); empty = no listener
//	AO_BAO_DIR        directory with broker-role-id, broker-secret-id, writer-role-id, writer-secret-id (the AppRole files, 0600, owned by this user)
func main() { os.Exit(run(context.Background())) }

func run(ctx context.Context) int {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	pool := start.OpenWithRetry(ctx, os.Getenv("AO_DSN"), 60*time.Second)
	if pool == nil {
		fmt.Fprintln(os.Stderr, "broker: database not reachable")
		return 1
	}
	defer pool.Close()
	b := &broker.Broker{Pool: pool, Log: log.New(os.Stdout, "broker: ", log.LstdFlags)}
	var writer *secrets.Client
	if dir := os.Getenv("AO_BAO_DIR"); dir != "" {
		addr := start.EnvOr("AO_BAO_ADDR", "http://127.0.0.1:8200")
		b.Vault = &secrets.Client{Addr: addr, Role: secrets.Role{RoleIDFile: dir + "/broker-role-id", SecretIDFile: dir + "/broker-secret-id"}}
		writer = &secrets.Client{Addr: addr, CacheTTL: -1, Role: secrets.Role{RoleIDFile: dir + "/writer-role-id", SecretIDFile: dir + "/writer-secret-id"}}
	}
	b.Writer = writer
	if sock := os.Getenv("AO_ADMIN_SOCK"); sock != "" {
		adm := &broker.Admin{B: b, Writer: writer, WebhookAddr: os.Getenv("AO_WEBHOOK_ADDR"), Mount: start.EnvOr("AO_BAO_MOUNT", "agent_orchestrator")}
		// phone alerts (POST /notify): the ntfy server is the owner's setting (ao.settings ntfy_url), the token is in the vault (AO_BAO_MOUNT, services/ntfy, field token)
		adm.CurateSock = os.Getenv("AO_HMS_CURATE_SOCK")
		adm.Ntfy = &broker.Ntfy{DB: pool, Mount: start.EnvOr("AO_BAO_MOUNT", "agent_orchestrator")}
		go adm.Ntfy.Keep(ctx) // warm before the first push, so a database down later does not stop it
		b.Health = adm.HealthWords
		if addr := os.Getenv("AO_WEBHOOK_ADDR"); addr != "" {
			srv := broker.NewHTTPServer(adm.Webhook(start.EnvOr("AO_BAO_MOUNT", "agent_orchestrator")))
			srv.Addr = addr
			go func() { <-ctx.Done(); srv.Close() }()
			go func() {
				if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					fmt.Fprintln(os.Stderr, "broker: webhook listener:", err)
				}
			}()
		}
		go func() {
			if dir := os.Getenv("AO_CONNECTOR_DIR"); dir != "" {
				uid, _ := strconv.Atoi(start.EnvOr("AO_CONNECTOR_UID", "0"))
				adm.Connectors = &connector.Runner{Root: dir, WorkRoot: start.EnvOr("AO_CONNECTOR_WORK", filepath.Join(filepath.Dir(dir), "connector-work")), TrustUID: uid}
			}
			adm.MemoryOff = os.Getenv("AO_MEMORY_URL") == ""
			if url := os.Getenv("AO_MEMORY_URL"); url != "" && writer != nil && b.Vault != nil {
				adm.Mem = &memory.Client{URL: strings.TrimRight(url, "/") + "/mcp"}
				adm.Memory = &memory.Provisioner{Reader: b.Vault, Writer: writer, Mount: start.EnvOr("AO_BAO_MOUNT", "agent_orchestrator"), Dir: start.EnvOr("AO_MEMORY_TOKENS_DIR", "/srv/ao_broker/hms-tokens")}
			}
			if err := adm.Serve(ctx, sock); err != nil {
				fmt.Fprintln(os.Stderr, "broker: admin socket:", err)
			}
		}()
	}
	if err := b.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "broker:", err)
		return 1
	}
	return 0
}
