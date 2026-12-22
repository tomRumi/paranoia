package broker

// The model key through the broker (slice 9C). A run is never given its provider's key: its harness's model API base URL is the loopback address of the run's own broker socket plus
// /model (render), and this handler forwards each request to the provider's base URL with the credential added. Which run, and so which provider and key, is known from the socket the
// request came in on, as for the tool gateway: a run cannot name another run's route. Nothing else about the request is changed and the response is flushed as it arrives, so a streamed
// answer passes through chunk by chunk. Native behaviour used: net/http/httputil.ReverseProxy (Rewrite, FlushInterval -1 flushes after each write).
// The one thing the proxy must know about a sign-in kind is the header its credential goes in: a bearer key in Authorization: Bearer, an Anthropic API key in x-api-key. Any other kind is
// refused; in particular the subscription token (anthropic_oauth) is never swapped by a proxy. The broker dials the provider itself: https only and never a private address (modeltransport),
// and what comes back is scrubbed of the key (modelscrub.go).

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"

	"agent_orchestrator/pkg/domain/integrations"
)

// modelBodyMax bounds a model request's body (a long conversation with pictures); the other routes are bounded by limited.
const modelBodyMax = 64 << 20

var errEncodedAnswer = errors.New("the provider's answer is in an encoding the broker cannot check for the key")

// modelProxy is the handler of /model/ for one live run.
func (lr *liveRun) modelProxy() http.Handler {
	var once sync.Mutex
	recorded := false
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := lr.grant.Provider
		if !p.ViaBroker() {
			http.Error(w, "this run's model key is not held by the broker", http.StatusNotFound)
			return
		}
		var keyHeader string
		switch integrations.AuthKind(p.Auth) {
		case integrations.AuthAnthropicKey:
			keyHeader = "X-Api-Key"
		case integrations.AuthBearer:
			keyHeader = "Authorization"
		default:
			http.Error(w, fmt.Sprintf("the model route serves an API key or a bearer key; %s is not proxied", p.Auth), http.StatusForbidden)
			return
		}
		if lr.b.Vault == nil {
			http.Error(w, "the broker has no vault", http.StatusServiceUnavailable)
			return
		}
		target, err := modelTarget(p.BaseURL, r.URL, lr.b.ModelPrivateOK)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		key, err := lr.b.Vault.Read(r.Context(), p.Key.Mount, p.Key.Path, p.Key.Field)
		if err != nil {
			http.Error(w, "the model key cannot be read from the vault", http.StatusBadGateway)
			return
		}
		once.Lock() // the first request of the run is on record (the name, never the value); a record that fails is tried again by the next request
		if !recorded {
			g := lr.grant
			lr.b.Pool.Exec(r.Context(), `UPDATE ao.secret_refs SET last_used_at=now(), last_used_by=$2 WHERE name=$1 AND removed_at IS NULL`, p.Key.Name, g.Agent+" run "+g.RunKey)
			if err := lr.b.recordHandout(r.Context(), g.AgentID, g.RunID, "provider key "+p.Key.Name+" used by the broker for the model calls of run "+g.RunKey+" (not handed to the run)"); err != nil {
				once.Unlock()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			recorded = true
		}
		once.Unlock()
		r.Body = http.MaxBytesReader(w, r.Body, modelBodyMax)
		rp := &httputil.ReverseProxy{
			FlushInterval: -1,
			Transport:     modelTransport(lr.b.UpstreamTLS, lr.b.ModelPrivateOK),
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.Out.URL, pr.Out.Host = target, target.Host
				h := pr.Out.Header
				h.Del("Authorization")
				h.Del("X-Api-Key")
				h.Del("Accept-Encoding") // the transport asks for gzip itself and undoes it, so the answer can be checked for the key
				if keyHeader == "Authorization" {
					h.Set("Authorization", "Bearer "+key)
				} else {
					h.Set(keyHeader, key)
				}
			},
			ModifyResponse: func(resp *http.Response) error { return scrubResponse(resp, key) },
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) { // the error text names the host, never a header
				http.Error(w, "the model provider did not answer: "+shorten(err), http.StatusBadGateway)
			},
		}
		rp.ServeHTTP(w, r)
	})
}

// modelTarget is the provider's URL for a request on /model/<rest>: the provider's base URL, then <rest>, and the query as it came. The provider must be https (privateOK, a test's own
// provider, also allows http). A path with a dot segment, an encoded dot or slash, or an empty segment (a trailing slash is the provider's own) is refused: the upstream path stays under the
// provider's base URL. (The server's mux already redirects such paths to their clean form; this is the rule the route does not leave to it.)
func modelTarget(base string, in *url.URL, privateOK bool) (*url.URL, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(privateOK && u.Scheme == "http")) {
		return nil, errors.New("the provider's base URL is not usable: the model route needs an https address")
	}
	rest, ok := strings.CutPrefix(in.EscapedPath(), "/model")
	if !ok || (rest != "" && rest[0] != '/') {
		return nil, errors.New("not a model route")
	}
	segs := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	for i, seg := range segs {
		if seg == "" && i < len(segs)-1 {
			return nil, fmt.Errorf("the path %q has an empty segment", rest)
		}
		if seg == ".." || seg == "." || strings.Contains(strings.ToLower(seg), "%2e") || strings.Contains(strings.ToLower(seg), "%2f") {
			return nil, fmt.Errorf("the path %q is not allowed", rest)
		}
	}
	out := *u
	out.RawPath = strings.TrimRight(u.EscapedPath(), "/") + rest
	if out.Path, err = url.PathUnescape(out.RawPath); err != nil {
		return nil, errors.New("the path is not valid")
	}
	out.RawQuery, out.Fragment = in.RawQuery, ""
	return &out, nil
}
