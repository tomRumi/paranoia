package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agent_orchestrator/pkg/contract"
	"agent_orchestrator/pkg/memory"
)

// RecallWait is how long the start of a run waits for memory in all: the run is not held back longer for a slow back end (it is told memory was unavailable and calls recall itself).
const RecallWait = 15 * time.Second

// Recall puts what the run is about to every memory server of the run's grant (a server that keeps notes and shows `recall`) and records the answer on the run (migration 0103), so the starting
// brief holds it whether or not the agent ever calls memory. What the run is about is the card's title and description, or, for a run with no card (a chat turn), the chat's newest owner message. It goes through the run's OWN broker socket, as any call of the run does: the gateway presents the run's agent's token, filters
// the tools and writes the tool_calls row, so a recall made for the run is the run's recall and nothing else (D17). Safe to repeat: a run already asked is left as it is. An error is returned
// only when the database cannot be written; a back end that fails is the recorded answer, not an error.
func (o *Opener) Recall(ctx context.Context, sp contract.WakeSpec, socketDir string) error {
	var raw []byte
	var done *string
	var title, body string
	err := o.Pool.QueryRow(ctx, `SELECT coalesce(r.grant_json,'{}'::jsonb), r.recall_status, coalesce(c.title,''), coalesce(c.body_md, (SELECT m.body FROM ao.messages m WHERE m.chat_id=r.chat_id AND m.role='user' ORDER BY m.id DESC LIMIT 1), '') FROM ao.runs r LEFT JOIN ao.cards c ON c.id=r.card_id WHERE r.run_key=$1`, sp.RunKey).Scan(&raw, &done, &title, &body)
	if err != nil || done != nil {
		return err
	}
	var g Grant
	json.Unmarshal(raw, &g)
	query := memory.RecallQuery(title, body)
	var asked []string
	for _, s := range g.Servers {
		if s.Keeps && s.shows("recall") {
			asked = append(asked, s.Name)
		}
	}
	if query == "" || len(asked) == 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, RecallWait)
	defer cancel()
	hc, closeConns := scopedUnixClient(socketDir + "/" + SocketName)
	defer closeConns()
	var answers []memory.Recalled
	for _, name := range asked {
		a := memory.Recalled{Server: name}
		if a.Text, err = recallOne(rctx, hc, name, query); err != nil {
			a.Err = firstLine(err.Error())
		}
		answers = append(answers, a)
	}
	status, text := memory.Brief(answers)
	_, err = o.Pool.Exec(ctx, `UPDATE ao.runs SET recall_status=$2, recall_md=$3 WHERE run_key=$1 AND recall_status IS NULL`, sp.RunKey, status, text)
	return err
}

func recallOne(ctx context.Context, hc *http.Client, server, query string) (string, error) {
	c := mcp.NewClient(&mcp.Implementation{Name: "ao-run-start", Version: "1"}, nil)
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: "http://broker/mcp/" + server, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return "", err
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "recall", Arguments: map[string]any{"query": query}})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text + "\n")
		}
	}
	if res.IsError {
		return "", fmt.Errorf("%s", strings.TrimSpace(b.String()))
	}
	return b.String(), nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160])
	}
	return strings.ToValidUTF8(s, "")
}
