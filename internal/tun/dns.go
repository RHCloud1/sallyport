//go:build linux

package tun

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/RHCloud1/sallyport/internal/client"
)

// resolver answers the VPN's DNS. Names that go direct are asked of the
// local network's DNS; the rest through the tunnel, so the answers suit the
// server's location and the lookups do not leak. It remembers which name
// each answered address belongs to, so connections can be routed by name.
type resolver struct {
	cli           *client.Client
	local, remote []string

	mu    sync.Mutex
	cache map[string]cached
	names map[netip.Addr]string
}

type cached struct {
	msg []byte
	exp time.Time
}

const (
	maxCache = 4096
	maxTTL   = 10 * time.Minute
)

func newResolver(cli *client.Client, local, remote []string) *resolver {
	if len(local) == 0 {
		local = []string{"223.5.5.5:53", "119.29.29.29:53"}
	}
	if len(remote) == 0 {
		remote = []string{"8.8.8.8:53", "1.1.1.1:53"}
	}
	return &resolver{cli: cli, local: local, remote: remote,
		cache: map[string]cached{}, names: map[netip.Addr]string{}}
}

func (r *resolver) nameOf(ip netip.Addr) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.names[ip]
}

func (r *resolver) serveUDP(c net.Conn) {
	b := make([]byte, 4096)
	for {
		_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := c.Read(b)
		if err != nil {
			return
		}
		q := append([]byte(nil), b[:n]...)
		go func() {
			if resp, err := r.answer(q); err == nil {
				_, _ = c.Write(resp)
			}
		}()
	}
}

func (r *resolver) serveTCP(c net.Conn) {
	for {
		_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(c, q); err != nil {
			return
		}
		resp, err := r.answer(q)
		if err != nil {
			return
		}
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(resp))), resp...)); err != nil {
			return
		}
	}
}

func (r *resolver) answer(q []byte) ([]byte, error) {
	var p dnsmessage.Parser
	h, err := p.Start(q)
	if err != nil {
		return nil, err
	}
	question, err := p.Question()
	if err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimSuffix(question.Name.String(), "."))
	direct := r.cli.Direct(name)
	// Proxied names get no IPv6 answers: the tunnel's far end may have no
	// IPv6, and apps then wait on addresses that never connect.
	if question.Type == dnsmessage.TypeAAAA && !direct {
		return empty(h, question)
	}
	key := name + "/" + question.Type.String()
	r.mu.Lock()
	c, ok := r.cache[key]
	r.mu.Unlock()
	if ok && time.Now().Before(c.exp) {
		return withID(c.msg, h.ID), nil
	}

	var resp []byte
	if direct {
		resp, err = r.askLocal(q)
	} else {
		resp, err = r.askRemote(q)
	}
	if err != nil {
		return nil, err
	}
	r.remember(key, name, resp)
	return withID(resp, h.ID), nil
}

func withID(msg []byte, id uint16) []byte {
	out := append([]byte(nil), msg...)
	binary.BigEndian.PutUint16(out, id)
	return out
}

func empty(h dnsmessage.Header, q dnsmessage.Question) ([]byte, error) {
	h.Response, h.RecursionAvailable, h.RCode = true, true, dnsmessage.RCodeSuccess
	b := dnsmessage.NewBuilder(nil, h)
	if err := b.StartQuestions(); err != nil {
		return nil, err
	}
	if err := b.Question(q); err != nil {
		return nil, err
	}
	return b.Finish()
}

// remember caches the answer for its TTL and records which name each
// returned address belongs to.
func (r *resolver) remember(key, name string, resp []byte) {
	var p dnsmessage.Parser
	h, err := p.Start(resp)
	if err != nil || h.RCode != dnsmessage.RCodeSuccess {
		return
	}
	_ = p.SkipAllQuestions()
	ttl := maxTTL
	var ips []netip.Addr
	for {
		ah, err := p.AnswerHeader()
		if err != nil {
			break
		}
		ttl = min(ttl, time.Duration(ah.TTL)*time.Second)
		switch ah.Type {
		case dnsmessage.TypeA:
			a, err := p.AResource()
			if err == nil {
				ips = append(ips, netip.AddrFrom4(a.A))
			}
		case dnsmessage.TypeAAAA:
			a, err := p.AAAAResource()
			if err == nil {
				ips = append(ips, netip.AddrFrom16(a.AAAA))
			}
		default:
			_ = p.SkipAnswer()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= maxCache {
		clear(r.cache)
	}
	if len(r.names) >= 4*maxCache {
		clear(r.names)
	}
	if ttl > 0 {
		r.cache[key] = cached{msg: resp, exp: time.Now().Add(ttl)}
	}
	for _, ip := range ips {
		r.names[ip] = name
	}
}

func (r *resolver) askLocal(q []byte) ([]byte, error) {
	var last error
	for _, srv := range r.local {
		c, err := net.DialTimeout("udp", srv, 3*time.Second)
		if err != nil {
			last = err
			continue
		}
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.Write(q); err != nil {
			c.Close()
			last = err
			continue
		}
		b := make([]byte, 4096)
		n, err := c.Read(b)
		c.Close()
		if err != nil {
			last = err
			continue
		}
		return b[:n], nil
	}
	return nil, last
}

func (r *resolver) askRemote(q []byte) ([]byte, error) {
	last := errors.New("no remote DNS")
	for _, srv := range r.remote {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		resp, err := r.askVia(ctx, srv, q)
		cancel()
		if err == nil {
			return resp, nil
		}
		last = err
	}
	return nil, last
}

// askVia sends a DNS-over-TCP query to srv through the tunnel.
func (r *resolver) askVia(ctx context.Context, srv string, q []byte) ([]byte, error) {
	msg := append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)
	c, err := r.cli.Dial(ctx, srv, msg)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	var l [2]byte
	if _, err := io.ReadFull(c, l[:]); err != nil {
		return nil, err
	}
	resp := make([]byte, binary.BigEndian.Uint16(l[:]))
	if _, err := io.ReadFull(c, resp); err != nil {
		return nil, err
	}
	return resp, nil
}
