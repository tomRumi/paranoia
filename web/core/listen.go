package core

import (
	"context"
	"net"
	"syscall"
)

const ipFreebind = 15 // IP_FREEBIND, linux/in.h

// Listen opens a TCP listener with IP_FREEBIND, so binding the tailnet address works even before tailscale0 has it
// (a boot race cannot fail the service).
func Listen(addr string) (net.Listener, error) {
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, ipFreebind, 1)
		}); err != nil {
			return err
		}
		return serr
	}}
	return lc.Listen(context.Background(), "tcp4", addr)
}
