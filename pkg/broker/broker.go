package broker

import (
	"agent_orchestrator/pkg/cut"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"agent_orchestrator/pkg/secrets"
	"agent_orchestrator/pkg/store"
)

// SocketName is the file a run's broker listens on, inside the run's socket directory (mounted at /run/factory in the container).
const SocketName = "broker.sock"

// Broker serves the live runs.
type Broker struct {
	Pool  *pgxpool.Pool
	Vault *secrets.Client // the read role (ao-broker); nil: no secret can be read, every credential-needing call is refused with words
	// Writer is the write role (ao-secret-writer), used only to save a refresh token the provider rotated (oauthrefresh.go); nil: such a save fails, in words.
	Writer *secrets.Client
	Log    *log.Logger
	// Poll is the safety poll of the live runs (design 2.3: NOTIFY and every 5 s). Zero: 5 s.
	Poll time.Duration
	// CallLimit bounds one call to a tool server. Zero: from the Limits page (callLimit); a test sets a short one.
	CallLimit time.Duration
	// ResearchUnit and ResearchPoll are the research wait's "minute" and how often its row is read (research.go); zero: a minute and a second. Tests set short ones.
	ResearchUnit, ResearchPoll time.Duration
	// RunCheckPickup and RunCheckPoll: how long run_check waits for the app to start a command, and how often it reads the row (runcheck.go); zero: the defaults. Tests set short ones.
	RunCheckPickup, RunCheckPoll time.Duration
	// UpstreamTLS is the TLS configuration of the connections to target servers (nil: the system's roots). Tests give it the certificate of their own server.
	UpstreamTLS *tls.Config
	// ModelPrivateOK lets the model route (modelproxy.go) dial a private or loopback address and use plain http: a test's own provider. Production leaves it false: https only, and a
	// connection to a private, loopback, link-local or tailnet address is refused at the dial, on what the name resolved to.
	ModelPrivateOK bool
	// Health asks the project's connector for its `health` (design 4.6) and says in words what is wrong with the target ("" when it works); nil: not asked. The broker process sets it
	// from the admin side (Admin.HealthWords); the broker itself knows no outside system.
	Health func(ctx context.Context, projectID int64, touched []string) (string, error)
	// Started is when this process started; a tool call still `sent` from before it is `unknown` (the broker died with it in flight).
	Started time.Time

	// OAuthLoopbackHTTP lets a token_url be http:// to this machine (a test's own provider); every other token endpoint must be https.
	OAuthLoopbackHTTP bool
	// SSHPrivateOKFile is the operator's list of private ranges the SSH tool may reach ("": SquidPrivateOK, the file the egress proxy reads); ownAddrs the box's own addresses (nil: its interfaces).
	SSHPrivateOKFile string
	ownAddrs         func() []net.IP
	oauth            oauthTokens // the access tokens of the oauth_refresh sign-ins

	mu   sync.Mutex
	runs map[string]*liveRun // by run key
	wake chan struct{}
}

type liveRun struct {
	grant Grant
	dir   string
	ln    net.Listener
	srv   *http.Server
	stop  context.CancelFunc
	b     *Broker
	gws   sync.Map // server name -> *gateway
}

func (b *Broker) logf(f string, a ...any) {
	if b.Log != nil {
		b.Log.Printf(f, a...)
	}
}

// Run serves until ctx ends: it opens a listener for every live run that has a grant, and closes the listener of every run that ended. A grant has no time of its own: it lasts as long as its run is live.
func (b *Broker) Run(ctx context.Context) error {
	b.mu.Lock()
	b.runs = map[string]*liveRun{}
	b.wake = make(chan struct{}, 1)
	b.mu.Unlock()
	if b.Started.IsZero() {
		b.Started = time.Now()
	}
	if err := b.markUnknown(ctx); err != nil {
		b.logf("mark unknown: %v", err)
	}
	go b.listen(ctx)
	poll := b.Poll
	if poll == 0 {
		poll = 5 * time.Second
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if err := b.sync(ctx); err != nil && ctx.Err() == nil {
			b.logf("sync: %v", err)
		}
		select {
		case <-ctx.Done():
			b.closeAll()
			return ctx.Err()
		case <-t.C:
		case <-b.wake:
		}
	}
}

// markUnknown: a write that was `sent` when a previous broker died is of unknown outcome (design 2.3): nobody knows whether it happened, and nothing retries it.
func (b *Broker) markUnknown(ctx context.Context) error {
	_, err := b.Pool.Exec(ctx, `UPDATE ao.tool_calls SET status='unknown', refusal='the broker stopped while this call was in flight; whether it happened is not known' WHERE status='sent' AND at < $1`, b.Started)
	return err
}

// listen wakes the loop on NOTIFY ao_broker (the app writes a grant and notifies), so a start does not wait for the poll.
func (b *Broker) listen(ctx context.Context) {
	store.Listen(ctx, b.Pool, "ao_broker", func() {
		select {
		case b.wake <- struct{}{}:
		default:
		}
	})
}

func (b *Broker) sync(ctx context.Context) error {
	rows, err := b.Pool.Query(ctx, `SELECT run_key, socket_dir, grant_json FROM ao.runs WHERE status IN ('starting','running') AND grant_json IS NOT NULL AND socket_dir IS NOT NULL`)
	if err != nil {
		return err
	}
	live := map[string]bool{}
	type row struct {
		key, dir string
		raw      []byte
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.key, &r.dir, &r.raw); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		live[r.key] = true
		b.mu.Lock()
		_, have := b.runs[r.key]
		b.mu.Unlock()
		if have {
			continue
		}
		var g Grant
		if err := json.Unmarshal(r.raw, &g); err != nil {
			b.logf("run %s: grant unreadable: %v", r.key, err)
			continue
		}
		if err := b.open(ctx, g, r.dir); err != nil {
			b.logf("run %s: cannot open its socket: %v", r.key, err)
		}
	}
	b.mu.Lock()
	var gone []*liveRun
	for k, lr := range b.runs {
		if !live[k] {
			gone = append(gone, lr)
			delete(b.runs, k)
		}
	}
	b.mu.Unlock()
	for _, lr := range gone {
		lr.close()
	}
	b.closeTakenBack(ctx)
	return nil
}

func (b *Broker) open(ctx context.Context, g Grant, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	sock := filepath.Join(dir, SocketName)
	os.Remove(sock) // a socket left by a dead broker
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o666); err != nil { // the container's uid is the app's; other host users cannot reach the directory (design 2.3)
		ln.Close()
		return err
	}
	rctx, cancel := context.WithCancel(context.Background())
	lr := &liveRun{grant: g, dir: dir, ln: ln, stop: cancel, b: b}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", lr.ready)
	mux.Handle("/mcp/factory", lr.factoryHandler())
	mux.HandleFunc("/mcp/{server}", lr.serverHandler)
	mux.Handle("/model/", lr.modelProxy()) // the model API with the run's key added by the broker (modelproxy.go)
	lr.srv = NewHTTPServer(limited(mux))
	lr.srv.BaseContext = func(net.Listener) context.Context { return rctx }
	b.mu.Lock()
	b.runs[g.RunKey] = lr
	b.mu.Unlock()
	go lr.srv.Serve(ln)
	go func() { // the grant ends when the run's socket is closed (sync, at the run's end)
		<-rctx.Done()
		b.mu.Lock()
		if cur := b.runs[g.RunKey]; cur == lr {
			delete(b.runs, g.RunKey)
		}
		b.mu.Unlock()
		lr.close()
	}()
	b.logf("run %s: socket open", g.RunKey)
	return nil
}

func (lr *liveRun) close() {
	lr.stop()
	if lr.srv != nil {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		lr.srv.Shutdown(c)
		cancel()
		lr.srv.Close()
	}
	os.Remove(filepath.Join(lr.dir, SocketName))
}

func (b *Broker) closeAll() {
	b.mu.Lock()
	rs := b.runs
	b.runs = map[string]*liveRun{}
	b.mu.Unlock()
	for _, lr := range rs {
		lr.close()
	}
}

// limited bounds a request's body.
func limited(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/model/") { // bounded by the model route itself
			next.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
		next.ServeHTTP(w, r)
	})
}

// Served lists the run keys with an open socket (tests, the admin socket).
func (b *Broker) Served() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var o []string
	for k := range b.runs {
		o = append(o, k)
	}
	return o
}

// --- tool_calls: intent first

// logSent writes the row BEFORE the call is forwarded, so a broker that dies in the middle leaves a row that says `sent` (and becomes `unknown` at the next start).
// A run whose session was deleted gets no row, so its call is not made.
func (lr *liveRun) logSent(ctx context.Context, q Querier, server, tool, class string, args json.RawMessage) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, args_redacted)
		SELECT id,$2::text,$3::text,$4::text,true,'sent',$5::jsonb FROM ao.runs WHERE id=$1 AND log_deleted_at IS NULL FOR SHARE RETURNING id`,
		lr.grant.RunID, server, tool, class, lr.redactedJSON(args)).Scan(&id)
	return id, err
}

func (lr *liveRun) logRefused(server, tool, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if len(tool) > 200 {
		tool = cut.At(tool, 200)
	}
	_, err := lr.b.Pool.Exec(ctx, `INSERT INTO ao.tool_calls(run_id, server, tool, class, allowed, status, refusal)
		SELECT id,$2::text,$3::text,'-',false,'refused',$4::text FROM ao.runs WHERE id=$1 AND log_deleted_at IS NULL FOR SHARE`, lr.grant.RunID, server, tool, why)
	if err != nil {
		lr.b.logf("run %s: cannot log a refusal: %v", lr.grant.RunKey, err)
	}
}

// logDone settles a row. why is the reason of a refusal or an error in words (the text the agent was given), kept in `refusal` so the run page shows it: a call that ended "error" with no
// reason on record leaves the owner to guess (R5-3: five refused results, each only "error"). It has the run's secret values taken out and is cut at 1000 characters.
func (lr *liveRun) logDone(id int64, status string, isErr bool, millis int64, result []byte, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sha := ""
	if result != nil {
		sha = sha256hex(result)
	}
	why = cut.Text(why) // a zero byte would leave the row unsettled; dropped first, or a secret written with one between its letters comes back together
	for _, x := range lr.b.knownSecrets(lr) {
		why = strings.ReplaceAll(why, x, "[redacted]")
	}
	if len(why) > 1000 {
		why = cut.At(why, 1000) + "..."
	}
	if _, err := lr.b.Pool.Exec(ctx, `UPDATE ao.tool_calls SET status=$2, is_error=$3, millis=$4, result_sha=NULLIF($5,''), refusal=NULLIF($6,'') WHERE id=$1`, id, status, isErr, millis, sha, why); err != nil {
		lr.b.logf("run %s: cannot finish a tool_calls row: %v", lr.grant.RunKey, err)
	}
}

// tooLargeToStore stands for arguments too large to keep (redactedJSON).
const tooLargeToStore = `{"truncated":true}`

// storedMax is the longest arguments the broker stores.
const storedMax = 8000

// redactedJSON removes every secret value this run's gateway has handed out from text that is about to be stored (design 7 "Redaction").
func (lr *liveRun) redactedJSON(b json.RawMessage) []byte {
	out, _ := scrubSecrets(b, lr.b.knownSecrets(lr))
	if keptSize(out) > storedMax {
		return []byte(tooLargeToStore)
	}
	return out
}

// keptSize bounds how long a compact JSON text is once the database keeps it: jsonb writes a number with an exponent out in full (1e100000 is 100,001 digits); nothing else grows.
func keptSize(b []byte) int {
	n := len(b)
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	for n <= storedMax {
		t, err := d.Token()
		if err != nil {
			break
		}
		num, _ := t.(json.Number)
		if i := strings.IndexAny(string(num), "eE"); i >= 0 {
			e, err := strconv.Atoi(string(num[i+1:]))
			if err != nil || e > storedMax || e < -storedMax {
				return storedMax + 1
			}
			n += max(e, -e)
		}
	}
	return n
}

// carriesSecret says whether a call's arguments hold one of the run's secret values (by value, as redaction finds them; design 7 "Redaction").
func (lr *liveRun) carriesSecret(args json.RawMessage) bool {
	_, found := scrubSecrets(args, lr.b.knownSecrets(lr))
	return found
}

// scrubSecrets finds the secret values in a JSON text by value: it decodes the text and looks in every string, keys included, so an escape in the JSON (a quote, a backslash, a
// \uXXXX for any character) cannot hide a value. It returns the text with each value replaced by [redacted] (the text unchanged when none is there) and whether one was found. A text
// that is not JSON is stored as null; it counts as carrying a secret if its raw bytes hold one.
func scrubSecrets(b []byte, secrets []string) ([]byte, bool) {
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if len(b) == 0 || d.Decode(&v) != nil || d.More() {
		return []byte("null"), slices.ContainsFunc(secrets, func(x string) bool { return strings.Contains(string(b), x) })
	}
	found := false
	var walk func(any) any
	str := func(s string) string {
		for _, x := range secrets {
			if strings.Contains(s, x) {
				found, s = true, strings.ReplaceAll(s, x, "[redacted]")
			}
		}
		return s
	}
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			return str(t)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			m := make(map[string]any, len(t))
			for k, x := range t {
				m[str(k)] = walk(x)
			}
			return m
		}
		return v
	}
	v = walk(v)
	if !found {
		return b, false
	}
	var out bytes.Buffer
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	e.Encode(v)
	return bytes.TrimRight(out.Bytes(), "\n"), true
}

// knownSecrets are the secret values of the run (cached reads, so this costs no extra call): the credentials its gateways use, the provider key the broker holds for it and what the run itself holds (scrubSecrets: the proxied provider key, the tool credentials of its env). Values under 8 characters are left out: they would match ordinary text. Redaction works with the values it got.
func (b *Broker) knownSecrets(lr *liveRun) []string {
	o, _ := b.readSecrets(lr)
	return o
}

// secretsReadable says whether every secret of the run could be read just now. On a server that keeps notes a call is checked against those values before it leaves (carriesSecret); a value
// that could not be read (the vault errs or is slow) is a check that was not made, so such a call is refused rather than let through.
func (lr *liveRun) secretsReadable() bool {
	_, ok := lr.b.readSecrets(lr)
	return ok
}

// readSecrets returns the readable values and whether all of them were. No vault at all reads nothing and is complete (no credential can be presented either).
func (b *Broker) readSecrets(lr *liveRun) (o []string, complete bool) {
	if b.Vault == nil {
		return o, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	refs := []*SecretRef{}
	for _, s := range lr.grant.Servers {
		refs = append(refs, s.secrets()...)
	}
	refs = append(refs, lr.grant.scrubSecrets()...)
	complete = true
	for _, ref := range refs {
		v, err := b.Vault.Read(ctx, ref.Mount, ref.Path, ref.Field)
		if err != nil {
			complete = false
			continue
		}
		if len(v) >= 8 {
			o = append(o, v)
		}
	}
	return o, complete
}

func sha256hex(b []byte) string { return fmt.Sprintf("%x", sum256(b)) }
