package broker

// The target policy of the SSH tool (slice 9B): the broker is on the host, so a command could be sent to the box itself or to a machine on its networks. The tool holds a target to the same
// refusal as the egress proxy (ops/squid/squid.conf): the ranges of integrations.PrivateIP, plus the box's own addresses, judged on what the name RESOLVES to and connected to at that
// address (a name cannot lead somewhere else between the check and the connection). The only way back in is the operator's, the same file squid reads: private-ok.conf.

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"agent_orchestrator/pkg/agentfs"
	"agent_orchestrator/pkg/domain/integrations"
)

// SquidPrivateOK is the operator's list of private ranges the proxy may reach (ops/squid/squid.conf includes it); the SSH tool reads the same lines.
const SquidPrivateOK = "/etc/squid/private-ok.conf"

// readPrivateOK reads the `acl private_ok dst <range>...` lines of the file; a file that is not there is an empty list (production has none).
func readPrivateOK(path string) ([]*net.IPNet, error) {
	t, err := agentfs.Open(filepath.Dir(path)) // a regular file, read with a cap, the way every host read of a file in a directory someone else may write is made
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer t.Close()
	raw, err := t.ReadFile(filepath.Base(path), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []*net.IPNet
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		w := strings.Fields(sc.Text())
		if len(w) < 4 || w[0] != "acl" || w[1] != "private_ok" || w[2] != "dst" {
			continue
		}
		for _, r := range w[3:] {
			if !strings.Contains(r, "/") {
				if ip := net.ParseIP(r); ip != nil && ip.To4() != nil {
					r += "/32"
				} else if ip != nil {
					r += "/128"
				}
			}
			if _, n, err := net.ParseCIDR(r); err == nil {
				out = append(out, n)
			}
		}
	}
	return out, sc.Err()
}

func ownAddresses() []net.IP {
	var out []net.IP
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out
}

// sshTarget resolves the target (host or host:port) and returns the address to connect to. Any address of it that is private or the box's own, and not named in private-ok.conf, refuses it.
func (b *Broker) sshTarget(ctx context.Context, hostport string) (string, error) {
	host, port := hostport, "22"
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		host, port = h, p
	}
	host = strings.Trim(host, "[]")
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		as, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil || len(as) == 0 {
			return "", fmt.Errorf("the host %s does not resolve", host)
		}
		for _, a := range as {
			ips = append(ips, a.IP)
		}
	}
	file := b.SSHPrivateOKFile
	if file == "" {
		file = SquidPrivateOK
	}
	ok, err := readPrivateOK(file)
	if err != nil {
		return "", fmt.Errorf("the operator's private-ok.conf cannot be read, so private targets stay refused: %v", err)
	}
	own := b.ownAddrs
	if own == nil {
		own = ownAddresses
	}
	mine := own()
	for _, ip := range ips {
		if !integrations.PrivateIP(ip) && !containsIP(mine, ip) {
			continue
		}
		allowed := false
		for _, n := range ok {
			allowed = allowed || n.Contains(ip)
		}
		if !allowed {
			return "", fmt.Errorf("the host %s is at %s, a private address or this machine's own, which the egress rules refuse for every run; only the operator's private-ok.conf (docs/install.md) allows it", host, ip)
		}
	}
	return net.JoinHostPort(ips[0].String(), port), nil
}

func containsIP(l []net.IP, ip net.IP) bool {
	for _, x := range l {
		if x.Equal(ip) {
			return true
		}
	}
	return false
}
