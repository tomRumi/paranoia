package main

import (
	"agent_orchestrator/pkg/cut"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"agent_orchestrator/pkg/broker"
	"agent_orchestrator/pkg/connector"
)

// connhealthCmd: `ao connhealth <project slug> ...` asks the broker's admin socket for each project's connector `health` (design 4.6) and prints one line each, exit 1 if any is not healthy.
// It is the product's own path: the same POST /connector/<project>/health that the engine's Connector makes (broker.AdminClient.Call, pkg/engine/deps.go), answered by Admin.runVerb
// (pkg/broker/connector.go), which holds the project's secrets and runs the connector as ao_broker. Run it as the app user (the admin socket's client) on the instance that holds the project:
// ops/outside-observed.sh does. It reads only: `health` writes nothing.
func connhealthCmd(ctx context.Context, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: ao connhealth <project slug> ...   (AO_ADMIN_SOCK)")
		return 2
	}
	adm := broker.AdminClient{Sock: envOr("AO_ADMIN_SOCK", "/srv/ao_app/run/admin/broker.sock")}
	rc := 0
	for _, slug := range args {
		cctx, cancel := context.WithTimeout(ctx, 6*time.Minute)
		line, ok := connectorHealthLine(cctx, adm.Call, slug)
		cancel()
		fmt.Println(line)
		if !ok {
			rc = 1
		}
	}
	return rc
}

// connectorHealthLine asks for one project's health through call and says in one line what came back: green only for a healthy answer. Whatever else came (a refusal, a connector that
// failed, an answer that is not the contract's JSON) is printed in the words it came with, never replaced by a word of ours.
func connectorHealthLine(ctx context.Context, call func(ctx context.Context, project, verb string, in any) ([]byte, error), slug string) (string, bool) {
	out, err := call(ctx, slug, "health", nil)
	var ae *broker.AdminError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
		return fmt.Sprintf("%s: not on this instance (the broker knows no project %q; it exists in the owner's config only): nothing to observe here", slug, slug), true
	case errors.As(err, &ae) && ae.Status == http.StatusConflict:
		return fmt.Sprintf("%s: has no connector: nothing to observe (%s)", slug, ae.Body), true
	case err != nil:
		return fmt.Sprintf("%s: health RED: %v", slug, err), false
	}
	h, perr := connector.ParseHealth(out)
	if perr != nil {
		return fmt.Sprintf("%s: health RED: the answer is not the contract's JSON (%v); the connector's words: %s", slug, perr, oneLine(out, 400)), false
	}
	bad := 0
	for _, v := range h.Points {
		if v != "ok" {
			bad++
		}
	}
	if h.Bad() {
		return fmt.Sprintf("%s: health RED: %s (%d points, %d bad)", slug, h.Words(), len(h.Points), bad), false
	}
	return fmt.Sprintf("%s: health OK (%d points, %d bad)", slug, len(h.Points), bad), true
}

func oneLine(b []byte, n int) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > n {
		s = cut.At(s, n) + "..."
	}
	return s
}
