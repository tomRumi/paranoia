package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Client calls hms's tools as one token. It is the same MCP client the broker's gateway uses (go-sdk Streamable HTTP), one short session per call: hms keeps no state a
// call depends on. The token goes in the Authorization header of this client's own requests and nowhere else.
type Client struct {
	URL  string // http://127.0.0.1:8766/mcp
	HTTP *http.Client
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(r)
}

// Call runs one tool and returns its text. A tool that answers with an error, or a server that does not answer, is an error.
func (c *Client) Call(ctx context.Context, token, tool string, args map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	base := http.DefaultTransport
	if c.HTTP != nil && c.HTTP.Transport != nil {
		base = c.HTTP.Transport
	}
	hc := &http.Client{Transport: bearer{token, base}}
	cl := mcp.NewClient(&mcp.Implementation{Name: "ao-memory", Version: "1"}, nil)
	cs, err := cl.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: c.URL, HTTPClient: hc, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
	if err != nil {
		return "", fmt.Errorf("memory service at %s: %w", c.URL, err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "", fmt.Errorf("memory %s: %w", tool, err)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	if res.IsError {
		return "", errors.New("memory " + tool + ": " + strings.TrimSpace(b.String()))
	}
	return b.String(), nil
}

// Note is one stored note as list_memory reports it.
type Note struct {
	ID      string `json:"id"`
	Short   string `json:"short"`
	Status  string `json:"status"`
	Kind    string `json:"kind"`
	Author  string `json:"author"` // the name of the token that learned it (Rights.Name)
	Created string `json:"created"`
	Text    string `json:"text"`
}

// Listing is list_memory's answer.
type Listing struct {
	Project string `json:"project"` // the namespace: one hms project per namespace
	Total   int    `json:"total"`
	Notes   []Note `json:"notes"`
}

// List reads the notes of one namespace (status "" = every status, "unverified" or "active"), all pages.
func (c *Client) List(ctx context.Context, token, project, status string) (Listing, error) {
	return listAll(func(tool string, args map[string]any) (string, error) { return c.Call(ctx, token, tool, args) }, project, status)
}

// listAll pages through list_memory (hms answers at most 200 notes a call).
func listAll(call Call, project, status string) (Listing, error) {
	var all Listing
	for off := 0; ; {
		out, err := call("list_memory", map[string]any{"project": project, "status": status, "limit": ListMax, "offset": off})
		if err != nil {
			return all, err
		}
		var l Listing
		if err := json.Unmarshal([]byte(out), &l); err != nil {
			return all, fmt.Errorf("list_memory answered something else: %w", err)
		}
		all.Project, all.Total = l.Project, l.Total
		all.Notes = append(all.Notes, l.Notes...)
		if off += len(l.Notes); len(l.Notes) == 0 || off >= l.Total {
			return all, nil
		}
	}
}

// ListMax is the most notes hms's list_memory answers in one call (its ListIn: "at most 200").
const ListMax = 200
