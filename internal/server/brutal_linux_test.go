package server

import (
	"crypto/tls"
	"errors"
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

// setBrutal must find the TCP socket under TLS; without the kernel module
// the kernel then refuses the congestion control by name.
func TestSetBrutalReachesSocket(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		if c, err := l.Accept(); err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	raw, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	err = setBrutal(tls.Client(raw, &tls.Config{}), 1e6, brutalGain, 1)
	switch {
	case err == nil:
		t.Log("tcp-brutal is loaded here")
	case errors.Is(err, unix.ENOENT):
	default:
		t.Fatalf("setBrutal: %v, want ENOENT (module not loaded) or success", err)
	}
}
