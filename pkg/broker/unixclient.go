package broker

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"

	"agent_orchestrator/pkg/domain/integrations"
)

// The ONE place the broker package builds an http.Transport (ci/gates/one-transport.sh refuses one anywhere else in non-test code). A Transport owns its pool of kept-alive connections, so one built
// per call and dropped leaves its connection open at both ends for good: 104,095 sockets held by `ao serve` and 104,089 by ao-broker after 27 days (2026-12-12). A transport is therefore built once
// per socket (or per TLS configuration) and shared; the pool is bounded by MaxIdleConnsPerHost and idles out.

const unixIdleTimeout = 30 * time.Second

var (
	unixMu  sync.Mutex
	unixTrs = map[string]*http.Transport{}
	tlsMu   sync.Mutex
	tlsTrs  = map[*tls.Config]*http.Transport{}
)

func newUnixTransport(sock string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
		MaxIdleConns: 2, MaxIdleConnsPerHost: 2, IdleConnTimeout: unixIdleTimeout,
	}
}

// unixClient is the client for the broker's long-lived socket (the admin socket): the transport and its connections are shared by every call; timeout is the call's own cap (zero: none, the
// request's context governs).
func unixClient(sock string, timeout time.Duration) *http.Client {
	unixMu.Lock()
	tr, ok := unixTrs[sock]
	if !ok {
		tr = newUnixTransport(sock)
		unixTrs[sock] = tr
	}
	unixMu.Unlock()
	return &http.Client{Transport: tr, Timeout: timeout}
}

// scopedUnixClient is the client for a socket that lives as long as one run (its directory goes with the run), so it is not kept: the caller runs done when its calls are over, which closes the
// connections.
func scopedUnixClient(sock string) (hc *http.Client, done func()) {
	tr := newUnixTransport(sock)
	return &http.Client{Transport: tr}, tr.CloseIdleConnections
}

// upstreamTransport is the transport to the back ends of the gateway: the default one, or (when the broker has its own TLS configuration) one clone of it per configuration, never one per call.
func upstreamTransport(cfg *tls.Config) http.RoundTripper {
	if cfg == nil {
		return http.DefaultTransport
	}
	tlsMu.Lock()
	defer tlsMu.Unlock()
	tr, ok := tlsTrs[cfg]
	if !ok {
		tr = http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = cfg
		tlsTrs[cfg] = tr
	}
	return tr
}

type modelTrKey struct {
	cfg       *tls.Config
	privateOK bool
}

var modelTrs = map[modelTrKey]*http.Transport{}

// modelTransport is the transport of the model route: one per configuration, never one per call. It dials the provider itself (no proxy of the environment) and refuses, at the connection and on
// the address the name resolved to, a private, loopback, link-local or tailnet address (integrations.PrivateIP, the ranges the egress proxy refuses for every run), so a provider row cannot
// turn the route into a way to the box or its networks. privateOK is a test's own provider.
func modelTransport(cfg *tls.Config, privateOK bool) http.RoundTripper {
	tlsMu.Lock()
	defer tlsMu.Unlock()
	k := modelTrKey{cfg, privateOK}
	tr, ok := modelTrs[k]
	if !ok {
		tr = http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		tr.TLSClientConfig = cfg
		d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		if !privateOK {
			d.Control = func(_, address string, _ syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if ip := net.ParseIP(host); err != nil || ip == nil || integrations.PrivateIP(ip) {
					return fmt.Errorf("the provider's address %s is private or this machine's own: the model route does not connect to it", address)
				}
				return nil
			}
		}
		tr.DialContext = d.DialContext
		modelTrs[k] = tr
	}
	return tr
}
