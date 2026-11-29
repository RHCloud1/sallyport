//go:build linux

// Package tun serves a TUN device (the Android VPN interface) with a
// user-space network stack: TCP goes through the tunnel or direct according
// to the client's mode, DNS is answered here, and UDP is only passed on for
// destinations that go direct, since the tunnel carries TCP only.
//
// The process must not be routed through the TUN itself (on Android the app
// excludes its own UID), so plain sockets here reach the real network.
package tun

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/xjasonlyu/tun2socks/v2/core"
	"github.com/xjasonlyu/tun2socks/v2/core/adapter"
	"github.com/xjasonlyu/tun2socks/v2/core/device/fdbased"

	"github.com/RHCloud1/sallyport/internal/client"
	"github.com/RHCloud1/sallyport/internal/proto"
)

type Options struct {
	FD     int
	MTU    uint32
	Client *client.Client
	// LocalDNS answers names that go direct, e.g. "223.5.5.5:53".
	LocalDNS []string
	// RemoteDNS answers everything else, asked through the tunnel over TCP.
	RemoteDNS []string
}

// Run serves the device until ctx ends.
func Run(ctx context.Context, o Options) error {
	dev, err := fdbased.Open(strconv.Itoa(o.FD), o.MTU, 0)
	if err != nil {
		return err
	}
	h := &handler{ctx: ctx, cli: o.Client, dns: newResolver(o.Client, o.LocalDNS, o.RemoteDNS)}
	st, err := core.CreateStack(&core.Config{LinkEndpoint: dev, TransportHandler: h})
	if err != nil {
		dev.Close()
		return err
	}
	<-ctx.Done()
	st.Close()
	dev.Close()
	return nil
}

type handler struct {
	ctx context.Context
	cli *client.Client
	dns *resolver
}

func dest(c adapter.TCPConn) netip.AddrPort {
	id := c.ID()
	ip, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	return netip.AddrPortFrom(ip.Unmap(), id.LocalPort)
}

func udpDest(c adapter.UDPConn) netip.AddrPort {
	id := c.ID()
	ip, _ := netip.AddrFromSlice(id.LocalAddress.AsSlice())
	return netip.AddrPortFrom(ip.Unmap(), id.LocalPort)
}

func (h *handler) HandleTCP(c adapter.TCPConn) {
	defer c.Close()
	dst := dest(c)
	if dst.Port() == 53 {
		h.dns.serveTCP(c)
		return
	}
	// Route by the name the app looked up when there is one: the rules
	// are mostly names, and the server then resolves the name itself.
	host := dst.Addr().String()
	name := h.dns.nameOf(dst.Addr())
	if name != "" {
		host = name
	}
	direct := h.cli.Direct(host) || (name != "" && h.cli.Direct(dst.Addr().String()))
	prefix := firstBytes(c)
	var out net.Conn
	var err error
	ctx, cancel := context.WithTimeout(h.ctx, 15*time.Second)
	if direct {
		var d net.Dialer
		out, err = d.DialContext(ctx, "tcp", dst.String())
		if err == nil && len(prefix) > 0 {
			_, err = out.Write(prefix)
		}
	} else {
		out, err = h.cli.Dial(ctx, net.JoinHostPort(host, strconv.Itoa(int(dst.Port()))), prefix)
	}
	cancel()
	if err != nil {
		return
	}
	defer out.Close()
	proto.Relay(c, out, time.Minute)
}

// firstBytes waits briefly for the app's first write (a TLS ClientHello,
// usually) so it travels with the stream header.
func firstBytes(c net.Conn) []byte {
	b := make([]byte, 4096)
	_ = c.SetReadDeadline(time.Now().Add(25 * time.Millisecond))
	n, _ := c.Read(b)
	_ = c.SetReadDeadline(time.Time{})
	return b[:n]
}

// HandleUDP is called on the stack's packet-processing goroutine, so the
// work moves elsewhere at once.
func (h *handler) HandleUDP(c adapter.UDPConn) { go h.serveUDP(c) }

func (h *handler) serveUDP(c adapter.UDPConn) {
	defer c.Close()
	dst := udpDest(c)
	if dst.Port() == 53 {
		h.dns.serveUDP(c)
		return
	}
	// The tunnel is TCP only. Direct destinations get a plain relay; the
	// rest is dropped, so apps fall back to TCP (QUIC does) rather than
	// leaking around the tunnel.
	if !h.cli.Direct(dst.Addr().String()) {
		return
	}
	out, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		return
	}
	defer out.Close()
	const idle = 2 * time.Minute
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		b := make([]byte, 64*1024)
		for {
			_ = src.SetReadDeadline(time.Now().Add(idle))
			n, err := src.Read(b)
			if err != nil {
				break
			}
			if _, err := dst.Write(b[:n]); err != nil {
				break
			}
		}
		done <- struct{}{}
	}
	go pipe(out, c)
	go pipe(c, out)
	<-done
}
