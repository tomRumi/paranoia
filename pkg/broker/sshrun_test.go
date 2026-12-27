package broker

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// sshd is an in-process SSH server with one scripted command set: "echo" answers hi, "big" writes without end, "wait" never answers, "exit3" ends with status 3.
type sshd struct {
	addr     string
	hostKey  ssh.PublicKey
	clientPK []byte // the client's private key, PEM
	mu       sync.Mutex
	ran      []string
	users    []string
	conns    atomic.Int64
}

func newKey(t *testing.T) (ssh.Signer, []byte) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sg, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return sg, pem.EncodeToMemory(blk)
}

func newSSHD(t *testing.T) *sshd {
	t.Helper()
	hostSigner, _ := newKey(t)
	clientSigner, clientPEM := newKey(t)
	s := &sshd{hostKey: hostSigner.PublicKey(), clientPK: clientPEM}
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) == string(clientSigner.PublicKey().Marshal()) {
			s.mu.Lock()
			s.users = append(s.users, c.User())
			s.mu.Unlock()
			return nil, nil
		}
		return nil, ssh.ErrNoAuth
	}}
	cfg.AddHostKey(hostSigner)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s.addr = ln.Addr().String()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			s.conns.Add(1)
			go s.serve(c, cfg)
		}
	}()
	return s
}

func (s *sshd) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	defer nc.Close()
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		ch, creqs, err := nch.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range creqs {
				if r.Type != "exec" {
					r.Reply(false, nil)
					continue
				}
				cmd := string(r.Payload[4:])
				s.mu.Lock()
				s.ran = append(s.ran, cmd)
				s.mu.Unlock()
				r.Reply(true, nil)
				switch cmd {
				case "echo", "'echo'": // quoted: what a server with a list of allowed commands sends
					ch.Write([]byte("hi\n"))
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
				case "exit3":
					ch.Stderr().Write([]byte("nope\n"))
					ch.SendRequest("exit-status", false, []byte{0, 0, 0, 3})
				case "big":
					buf := []byte(strings.Repeat("x", 1024))
					for {
						if _, err := ch.Write(buf); err != nil {
							break
						}
					}
				case "wait":
					<-time.After(time.Minute)
				}
				ch.Close()
				return
			}
		}()
	}
	conn.Close()
}

func (s *sshd) knownHosts() []byte {
	return []byte(strings.Replace(s.addr, "127.0.0.1:", "[127.0.0.1]:", 1) + " " + string(ssh.MarshalAuthorizedKey(s.hostKey)))
}

var testLimits = sshLimits{Timeout: 5 * time.Second, MaxOutput: 4096}

func TestSSHRunsACommandAsTheUser(t *testing.T) {
	s := newSSHD(t)
	res, err := sshRun(context.Background(), s.clientPK, s.knownHosts(), s.addr, "", "deploy", "echo", testLimits)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != "hi\n" || res.ExitCode != 0 || res.Truncated || res.TimedOut {
		t.Fatalf("result %+v", res)
	}
	if len(s.users) != 1 || s.users[0] != "deploy" {
		t.Fatalf("the server saw users %v", s.users)
	}
	res, err = sshRun(context.Background(), s.clientPK, s.knownHosts(), s.addr, "", "deploy", "exit3", testLimits)
	if err != nil || res.ExitCode != 3 || res.Stderr != "nope\n" {
		t.Fatalf("exit status: %+v, %v", res, err)
	}
}

func TestSSHRefusesAHostKeyThatIsNotTheKnownOne(t *testing.T) {
	s := newSSHD(t)
	other, _ := newKey(t)
	wrong := []byte(strings.Replace(s.addr, "127.0.0.1:", "[127.0.0.1]:", 1) + " " + string(ssh.MarshalAuthorizedKey(other.PublicKey())))
	if _, err := sshRun(context.Background(), s.clientPK, wrong, s.addr, "", "deploy", "echo", testLimits); err == nil {
		t.Fatal("a host whose key differs from known_hosts was trusted")
	}
	// a host that known_hosts does not list at all is refused too: no trust on first use
	unlisted := []byte("[10.9.9.9]:22 " + string(ssh.MarshalAuthorizedKey(s.hostKey)))
	if _, err := sshRun(context.Background(), s.clientPK, unlisted, s.addr, "", "deploy", "echo", testLimits); err == nil {
		t.Fatal("a host that known_hosts does not list was trusted")
	}
	if len(s.ran) != 0 || len(s.users) != 0 {
		t.Fatalf("the server was signed in to (%v) or ran %v although the host key was refused", s.users, s.ran)
	}
}

func TestSSHKeepsAtMostTheOutputBound(t *testing.T) {
	s := newSSHD(t)
	lim := sshLimits{Timeout: 10 * time.Second, MaxOutput: 2048}
	res, err := sshRun(context.Background(), s.clientPK, s.knownHosts(), s.addr, "", "deploy", "big", lim)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || len(res.Stdout)+len(res.Stderr) != 2048 {
		t.Fatalf("truncated=%v, kept %d bytes, want 2048", res.Truncated, len(res.Stdout)+len(res.Stderr))
	}
}

func TestSSHEndsACommandThatRunsTooLong(t *testing.T) {
	s := newSSHD(t)
	lim := sshLimits{Timeout: 700 * time.Millisecond, MaxOutput: 2048}
	t0 := time.Now()
	res, err := sshRun(context.Background(), s.clientPK, s.knownHosts(), s.addr, "", "deploy", "wait", lim)
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || time.Since(t0) > 5*time.Second {
		t.Fatalf("timedOut=%v after %v, want it ended at 0.7 s (over 5 s a busy server can be the cause)", res.TimedOut, time.Since(t0))
	}
}
