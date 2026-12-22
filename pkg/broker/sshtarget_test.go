package broker

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeOK(t *testing.T, lines string) string {
	p := filepath.Join(t.TempDir(), "private-ok.conf")
	if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The SSH tool refuses the targets the egress proxy refuses (private ranges, the tailnet, loopback, link-local) and the box's own addresses, whatever name leads there; the operator's
// private-ok.conf lines are the only way back in.
func TestSSHTargetsAreHeldToTheEgressRules(t *testing.T) {
	ctx := context.Background()
	b := &Broker{SSHPrivateOKFile: writeOK(t, "# production has none\n"), ownAddrs: func() []net.IP { return []net.IP{net.ParseIP("203.0.113.7")} }}
	for _, h := range []string{"127.0.0.1", "127.0.0.1:2222", "localhost", "10.1.2.3", "172.16.0.9", "192.168.1.1", "100.64.1.2", "100.100.100.100", "169.254.169.254", "[::1]:22", "::1", "fc00::1", "fe80::1", "0.0.0.0", "203.0.113.7"} {
		if _, err := b.sshTarget(ctx, h); err == nil || !strings.Contains(err.Error(), "private-ok.conf") {
			t.Errorf("%s: want a refusal naming private-ok.conf, got %v", h, err)
		}
	}
	dial, err := b.sshTarget(ctx, "93.184.216.34:2200")
	if err != nil || dial != "93.184.216.34:2200" {
		t.Errorf("a public address: %q %v", dial, err)
	}
	if dial, err = b.sshTarget(ctx, "93.184.216.34"); err != nil || dial != "93.184.216.34:22" {
		t.Errorf("the default port: %q %v", dial, err)
	}
	// the operator's list: the same lines squid reads
	b.SSHPrivateOKFile = writeOK(t, "# ranges\nacl private_ok dst 10.1.2.0/24 192.0.2.1\nhttp_access allow private_ok\n")
	for _, h := range []string{"10.1.2.3", "192.0.2.1:2222"} {
		if _, err := b.sshTarget(ctx, h); err != nil {
			t.Errorf("%s is in private-ok.conf: %v", h, err)
		}
	}
	if _, err := b.sshTarget(ctx, "10.1.3.3"); err == nil {
		t.Error("10.1.3.3 is outside the listed range")
	}
	// a missing file is an empty list; an unreadable one keeps everything refused
	b.SSHPrivateOKFile = filepath.Join(t.TempDir(), "none")
	if _, err := b.sshTarget(ctx, "10.1.2.3"); err == nil {
		t.Error("no private-ok.conf: a private target was accepted")
	}
	b.SSHPrivateOKFile = t.TempDir() // a directory: not readable as a file
	if _, err := b.sshTarget(ctx, "93.184.216.34"); err == nil {
		t.Error("an unreadable private-ok.conf must stop the call")
	}
}
