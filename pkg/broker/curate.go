package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"agent_orchestrator/pkg/cut"
	"agent_orchestrator/pkg/memory"
)

// CurateTimeout is how long one curation request may take: the helper's own limit (ops/memory/ao-hms-curate).
const CurateTimeout = 15 * time.Minute

// memoryCurate hands one `curate -pending` or `curate -submit` to the helper that runs as the memory service's user. Only for a project that exists and is not archived.
func (a *Admin) memoryCurate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Namespace string `json:"namespace"`
		Verb      string `json:"verb"`
		Max       int    `json:"max"`
		Answer    string `json:"answer"`
	}
	if a.CurateSock == "" || json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in) != nil || !memory.ValidNamespace(in.Namespace) || (in.Verb != "pending" && in.Verb != "submit") {
		http.Error(w, "refused: the memory service's curation is not set up on this broker (AO_HMS_CURATE_SOCK), or the request cannot be read", http.StatusBadRequest)
		return
	}
	var live bool
	if err := a.B.Pool.QueryRow(r.Context(), `SELECT EXISTS (SELECT 1 FROM ao.projects WHERE 'ao-p-'||slug=$1 AND archived_at IS NULL)`, in.Namespace).Scan(&live); err != nil || !live {
		http.Error(w, "refused: "+in.Namespace+" is not the memory of a project that is there and not archived", http.StatusBadRequest)
		return
	}
	req := fmt.Sprintf("pending %s %d\n", in.Namespace, in.Max)
	if in.Verb == "submit" {
		req = fmt.Sprintf("submit %s %d\n%s", in.Namespace, len(in.Answer), in.Answer)
	}
	out, err := askCurate(r.Context(), a.CurateSock, req)
	if err != nil {
		http.Error(w, shorten(err), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, out)
}

// askCurate is the helper's protocol: the request; back "<exit code> <bytes of stdout>\n", stdout, stderr.
func askCurate(ctx context.Context, sock, req string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, CurateTimeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		return "", fmt.Errorf("the memory service's curation socket does not answer: %w", err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	// a helper that refuses does not read the rest, so a failed write is told by its reply where there is one
	_, werr := io.WriteString(conn, req)
	b := bufio.NewReader(conn)
	head, err := b.ReadString('\n')
	code, size, _ := strings.Cut(strings.TrimSpace(head), " ")
	rc, e1 := strconv.Atoi(code)
	n, e2 := strconv.Atoi(size)
	if err != nil || e1 != nil || e2 != nil || n < 0 || n > 8<<20 {
		return "", fmt.Errorf("the memory service's curation gave no answer (%v)", cmpErr(werr, err))
	}
	out := make([]byte, n)
	if _, err := io.ReadFull(b, out); err != nil {
		return "", fmt.Errorf("the memory service's curation was cut off: %w", err)
	}
	said, _ := io.ReadAll(io.LimitReader(b, 4000))
	if rc != 0 {
		return "", fmt.Errorf("the memory service's curate failed (exit %d): %s", rc, cut.Short(strings.TrimSpace(string(said)+" "+string(out)), 300))
	}
	return string(out), nil
}

func cmpErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
