package main

import (
	"io"
	"net"
	"path/filepath"
	"testing"
)

// The forwarder copies a request to the Unix socket and the answer back, and a socket that is not there closes the client.
func TestForward(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ul, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ul.Close()
	go func() {
		c, err := ul.Accept()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(c)
		c.Write(append([]byte("echo:"), b...))
		c.Close()
	}()
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	go func() {
		c, _ := tl.Accept()
		forward(c, sock)
	}()
	c, err := net.Dial("tcp", tl.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hello"))
	c.(*net.TCPConn).CloseWrite()
	got, _ := io.ReadAll(c)
	if string(got) != "echo:hello" {
		t.Fatalf("got %q", got)
	}

	tl2, _ := net.Listen("tcp", "127.0.0.1:0")
	defer tl2.Close()
	go func() {
		c, _ := tl2.Accept()
		forward(c, filepath.Join(t.TempDir(), "absent"))
	}()
	c2, _ := net.Dial("tcp", tl2.Addr().String())
	if b, _ := io.ReadAll(c2); len(b) != 0 {
		t.Fatalf("a missing socket must close the client with nothing: %q", b)
	}
}
