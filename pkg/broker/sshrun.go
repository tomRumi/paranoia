package broker

// The broker's own SSH client (slice 9B): one command on one host, with the key and the known_hosts of a vault entry. The key never leaves this file's callers: a run gets the
// command's output and nothing else. The host key is held strictly to the known_hosts of the credential, so a host that is not in it is refused, never trusted on first use.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agent_orchestrator/pkg/contract"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshLimits are the owner's bounds of one command (Settings > Limits): how long it may run and how much output is kept.
type sshLimits struct {
	Timeout   time.Duration
	MaxOutput int // bytes of stdout and stderr together
}

// sshResult is what a command did. Stdout and Stderr hold at most MaxOutput bytes together; Truncated says the command wrote more and was ended; TimedOut says it ran too long and was ended.
type sshResult struct {
	Stdout, Stderr string
	ExitCode       int
	Truncated      bool
	TimedOut       bool
}

// sshHostKeys reads known_hosts text into the strict host key check and the key algorithms it holds. The file is written only for the moment the library reads it (the library parses
// files, not text) and holds public keys only. The server must present one of the key types the file holds, or negotiation would end on a key the file cannot judge.
func sshHostKeys(knownHosts []byte) (ssh.HostKeyCallback, []string, error) {
	var algos []string
	for rest := knownHosts; len(rest) > 0; {
		_, _, key, _, r, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			break // the end of the text, or a line the library reads itself and refuses below
		}
		rest = r
		if key.Type() == ssh.KeyAlgoRSA {
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			algos = append(algos, key.Type())
		}
	}
	dir, err := os.MkdirTemp("", "ao-known-hosts-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(p, knownHosts, 0o600); err != nil {
		return nil, nil, err
	}
	cb, err := knownhosts.New(p)
	if err != nil {
		return nil, nil, err
	}
	if len(algos) == 0 {
		return nil, nil, errors.New("holds no host key")
	}
	return cb, algos, nil
}

// boundedOutput keeps the first max bytes written to it, across both streams, and calls over once when a write goes past them.
type boundedOutput struct {
	mu      sync.Mutex
	max     int
	n       int
	over    func()
	tripped bool
}

type boundedStream struct {
	b   *boundedOutput
	buf bytes.Buffer
}

func (s *boundedStream) Write(p []byte) (int, error) {
	b := s.b
	b.mu.Lock()
	defer b.mu.Unlock()
	room := b.max - b.n
	if room > len(p) {
		room = len(p)
	}
	if room > 0 {
		s.buf.Write(p[:room])
		b.n += room
	}
	if room < len(p) && !b.tripped {
		b.tripped = true
		go b.over()
	}
	return len(p), nil
}

// sshRun runs command as user on host (host or host:port; port 22 when none; dial, when set, is the address to connect to instead of the name) and returns what it wrote. A host key that known_hosts does not hold, or holds as another key, is refused
// before anything is sent. An error is a failure to run it (words safe to show: they never name the key).
func sshRun(ctx context.Context, key, knownHosts []byte, host, dial, user, command string, lim sshLimits) (sshResult, error) {
	var res sshResult
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return res, errors.New("the private key of the credential is not a key SSH can read (an unencrypted OpenSSH or PEM key)")
	}
	hostKey, algos, err := sshHostKeys(knownHosts)
	if err != nil {
		return res, fmt.Errorf("the known_hosts of the credential cannot be used: %w", err)
	}
	addr := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(host, "22")
	}
	cfg := &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hostKey, HostKeyAlgorithms: algos, Timeout: lim.Timeout}
	ctx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()
	var d net.Dialer
	to := addr
	if dial != "" { // the address the target policy resolved and approved: the name is only what the host key is looked up by
		to = dial
	}
	conn, err := d.DialContext(ctx, "tcp", to)
	if err != nil {
		return res, fmt.Errorf("cannot reach %s: %w", addr, err)
	}
	// ending the connection is how a command is stopped, whichever limit stops it
	go func() { <-ctx.Done(); conn.Close() }()
	c, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		if ctx.Err() != nil {
			res.TimedOut = true
			return res, fmt.Errorf("no ssh session with %s in %s", addr, lim.Timeout)
		}
		return res, fmt.Errorf("ssh to %s refused: %w", addr, err)
	}
	client := ssh.NewClient(c, chans, reqs)
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return res, fmt.Errorf("ssh session on %s: %w", addr, err)
	}
	defer sess.Close()
	out := &boundedOutput{max: lim.MaxOutput, over: cancel}
	so, se := &boundedStream{b: out}, &boundedStream{b: out}
	sess.Stdout, sess.Stderr = so, se
	runErr := sess.Start(command)
	if runErr != nil {
		if ctx.Err() == nil && strings.HasPrefix(runErr.Error(), "ssh: command ") { // the server said no to the request: nothing runs
			return res, fmt.Errorf("the command on %s was not started: the server refused it", addr)
		}
	} else {
		runErr = sess.Wait()
	}
	res.Stdout, res.Stderr = so.buf.String(), se.buf.String()
	out.mu.Lock()
	res.Truncated = out.tripped
	out.mu.Unlock()
	var ee *ssh.ExitError
	switch {
	case res.Truncated:
		return res, nil
	case ctx.Err() != nil:
		res.TimedOut = true
		return res, nil
	case runErr == nil:
		return res, nil
	case errors.As(runErr, &ee):
		res.ExitCode = ee.ExitStatus()
		return res, nil
	}
	return res, contract.Unknown(fmt.Sprintf("the command on %s did not finish: %s", addr, runErr))
}
