//go:build linux

package tun

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/RHCloud1/sallyport/internal/client"
	"github.com/RHCloud1/sallyport/internal/door"
	"github.com/RHCloud1/sallyport/internal/server"
)

// TestEndToEnd plays the phone: a second network stack on the other end of
// a socket pair stands in for the apps behind the VPN interface. It looks
// names up through the VPN DNS and fetches pages, and the server's target
// log shows what went through the tunnel. It needs internet access.
func TestEndToEnd(t *testing.T) {
	if os.Getenv("SALLYPORT_NET_TEST") == "" {
		t.Skip("set SALLYPORT_NET_TEST=1 (needs internet)")
	}
	dir := t.TempDir()
	key := door.NewKey()
	certFile, keyFile := selfSigned(t, dir)
	cfg := fmt.Sprintf(`{"listen":"127.0.0.1:0","tls_cert":%q,"tls_key":%q,"users":[{"name":"t","key":%q}],"log_targets":true}`,
		certFile, keyFile, key.String())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg = strings.Replace(cfg, "127.0.0.1:0", ln.Addr().String(), 1)
	ln.Close()
	path := filepath.Join(dir, "server.json")
	os.WriteFile(path, []byte(cfg), 0o600)
	srv, err := server.New(path)
	if err != nil {
		t.Fatal(err)
	}
	logR, logW, _ := os.Pipe()
	targets := make(chan string, 100)
	go func() {
		sc := bufio.NewScanner(logR)
		for sc.Scan() {
			if i := strings.Index(sc.Text(), "target="); i >= 0 {
				targets <- sc.Text()[i+len("target="):]
			}
		}
	}()
	log.SetOutput(io.MultiWriter(os.Stderr, logW))
	go srv.ListenAndServe()
	time.Sleep(200 * time.Millisecond)

	host, port, _ := net.SplitHostPort(ln.Addr().String())
	ccfg := &client.Config{Server: host, Key: key.String(), Mode: client.ModeRule}
	fmt.Sscan(port, &ccfg.Port)
	if err := ccfg.Normalize(); err != nil {
		t.Fatal(err)
	}
	ccfg.Insecure = true // the test certificate is self-signed
	cli, err := client.New(ccfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli.Start(ctx)

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET, 0)
	if err != nil {
		t.Fatal(err)
	}
	unix.SetNonblock(fds[0], true)
	go Run(ctx, Options{FD: fds[0], MTU: 1500, Client: cli})
	phone := phoneStack(t, fds[1])

	lookup := func(name string) string {
		c, err := gonet.DialUDP(phone, nil, &tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4([4]byte{172, 19, 0, 2}), Port: 53}, ipv4.ProtocolNumber)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		q, _ := (&dnsmessage.Message{
			Header:    dnsmessage.Header{ID: 7, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name + "."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
		}).Pack()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		c.Write(q)
		b := make([]byte, 2048)
		n, err := c.Read(b)
		if err != nil {
			t.Fatalf("lookup %s: %v", name, err)
		}
		var m dnsmessage.Message
		if err := m.Unpack(b[:n]); err != nil {
			t.Fatal(err)
		}
		for _, a := range m.Answers {
			if r, ok := a.Body.(*dnsmessage.AResource); ok {
				return net.IP(r.A[:]).String()
			}
		}
		t.Fatalf("no A record for %s", name)
		return ""
	}
	fetch := func(name string) int {
		ip := lookup(name)
		hc := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				_, p, _ := net.SplitHostPort(addr)
				var pn uint16
				fmt.Sscan(p, &pn)
				var a4 [4]byte
				copy(a4[:], net.ParseIP(ip).To4())
				return gonet.DialContextTCP(ctx, phone, tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(a4), Port: pn}, ipv4.ProtocolNumber)
			},
		}}
		resp, err := hc.Get("http://" + name + "/")
		if err != nil {
			st := phone.Stats()
			t.Fatalf("fetch %s (%s): %v; tcp sent=%d recv=%d ip sent=%d recv=%d", name, ip, err,
				st.TCP.SegmentsSent.Value(), st.TCP.ValidSegmentsReceived.Value(), st.IP.PacketsSent.Value(), st.IP.PacketsReceived.Value())
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	t.Logf("example.com -> %d", fetch("example.com"))
	t.Logf("www.baidu.com -> %d", fetch("www.baidu.com"))
	cli.SetMode(client.ModeGlobal)
	t.Logf("global: www.qq.com -> %d", fetch("www.qq.com"))

	time.Sleep(300 * time.Millisecond)
	close(targets)
	var seen []string
	for tg := range targets {
		seen = append(seen, tg)
	}
	t.Logf("through the tunnel: %v", seen)
	joined := strings.Join(seen, " ")
	if !strings.Contains(joined, "example.com:80") {
		t.Error("example.com did not go through the tunnel by name")
	}
	if !strings.Contains(joined, "8.8.8.8:53") {
		t.Error("remote DNS did not go through the tunnel")
	}
	if strings.Contains(joined, "baidu") {
		t.Error("baidu went through the tunnel in rule mode")
	}
	if !strings.Contains(joined, "www.qq.com:80") {
		t.Error("qq did not go through the tunnel in global mode")
	}
}

func phoneStack(t *testing.T, fd int) *stack.Stack {
	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	unix.SetNonblock(fd, true)
	ep, err := fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: 1500})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateNIC(1, ep); err != nil {
		t.Fatal(err)
	}
	s.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddrFrom4([4]byte{172, 19, 0, 1}).WithPrefix(),
	}, stack.AddressProperties{})
	s.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})
	return s
}

func selfSigned(t *testing.T, dir string) (string, string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(k)
	cf, kf := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	os.WriteFile(cf, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(kf, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600)
	return cf, kf
}
