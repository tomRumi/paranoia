// Command sockfwd listens on 127.0.0.1:<port> and copies bytes to a Unix socket (design 8.1). It exists because a run is on an --internal network with no TCP route to the host, while
// Pi and the Claude CLI take an HTTP base URL: the harness's glue starts it inside the container, and the broker's per-run socket is reached through it. It holds no secret and does
// nothing else. If the agent kills it, it harms only its own run.
//
// Usage: sockfwd -listen 127.0.0.1:8900 -sock /run/factory/broker.sock
package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8900", "address to listen on; the host must be a loopback address")
	sock := flag.String("sock", "/run/factory/broker.sock", "the Unix socket to forward to")
	flag.Parse()
	if h, _, err := net.SplitHostPort(*listen); err != nil || !(h == "127.0.0.1" || h == "::1" || h == "localhost") {
		fmt.Fprintln(os.Stderr, "sockfwd: refusing to listen on anything but loopback:", *listen)
		os.Exit(2)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sockfwd:", err)
		os.Exit(1)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			fmt.Fprintln(os.Stderr, "sockfwd:", err)
			os.Exit(1)
		}
		go forward(c, *sock)
	}
}

// forward copies both ways until either side ends. A socket that does not answer closes the client at once, which its HTTP client reads as a refused connection.
func forward(c net.Conn, sock string) {
	defer c.Close()
	u, err := net.DialTimeout("unix", sock, 5*time.Second)
	if err != nil {
		if !strings.Contains(err.Error(), "no such file") {
			fmt.Fprintln(os.Stderr, "sockfwd: dial:", err)
		}
		return
	}
	defer u.Close()
	var wg sync.WaitGroup
	wg.Add(2)
	half := func(dst, src net.Conn) {
		defer wg.Done()
		io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
	}
	go half(u, c)
	go half(c, u)
	wg.Wait()
}
