//go:build android

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/RHCloud1/sallyport/internal/client"
	"github.com/RHCloud1/sallyport/internal/tun"
)

// runPlatform adds "tun", which the Android app runs as a child process:
//
//	sallyport tun -fdsock NAME -link LINK [-mode rule] [-dns IP,IP] [-brutal MBPS]
//
// It receives the VPN interface over the abstract unix socket NAME, takes
// "mode rule" / "mode global" lines on stdin, and exits when stdin closes,
// so it never outlives the app. Progress goes to stdout as "ready" or
// "error: ...".
func runPlatform(cmd string, args []string) bool {
	if cmd != "tun" {
		return false
	}
	fs := flag.NewFlagSet("tun", flag.ExitOnError)
	sock := fs.String("fdsock", "", "abstract socket the app sends the TUN fd on")
	link := fs.String("link", "", "share link")
	mode := fs.String("mode", client.ModeRule, "global or rule")
	dns := fs.String("dns", "", "the phone network's DNS servers, comma separated")
	mtu := fs.Uint("mtu", 1500, "TUN MTU")
	brutal := fs.Int("brutal", 0, "download Mbps for TCP Brutal, 0 off")
	fs.Parse(args)
	need(*sock, *link)
	log.SetOutput(os.Stderr)

	var local []string
	for _, s := range strings.Split(*dns, ",") {
		if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
			local = append(local, net.JoinHostPort(ip.String(), "53"))
		}
	}
	local = append(local, "223.5.5.5:53", "119.29.29.29:53")
	// No /etc/resolv.conf on Android: Go would ask 127.0.0.1. The server's
	// own name is resolved with the phone network's DNS instead.
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			var last error
			for _, srv := range local {
				c, err := d.DialContext(ctx, network, srv)
				if err == nil {
					return c, nil
				}
				last = err
			}
			return nil, last
		},
	}

	cfg, err := client.FromLink(*link)
	if err == nil {
		cfg.Mode = *mode
		cfg.BrutalMbps = *brutal
		err = cfg.Normalize()
	}
	if err != nil {
		fatal(err)
	}
	cli, err := client.New(cfg)
	if err != nil {
		fatal(err)
	}
	fd, err := receiveFD(*sock)
	if err != nil {
		fatal(fmt.Errorf("receive tun fd: %w", err))
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			if m, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "mode "); ok {
				cli.SetMode(m)
				log.Printf("mode %s", m)
			}
		}
		cancel()
	}()
	cli.Start(ctx)
	fmt.Println("ready")
	if err := tun.Run(ctx, tun.Options{FD: fd, MTU: uint32(*mtu), Client: cli, LocalDNS: local}); err != nil {
		fatal(err)
	}
	return true
}

func fatal(err error) {
	fmt.Println("error: " + err.Error())
	os.Exit(1)
}

// receiveFD connects to the app's abstract socket and takes the one file
// descriptor it sends.
func receiveFD(name string) (int, error) {
	c, err := net.DialTimeout("unix", "@"+name, 5*time.Second)
	if err != nil {
		return -1, err
	}
	defer c.Close()
	uc := c.(*net.UnixConn)
	_ = uc.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 1)
	oob := make([]byte, unix.CmsgSpace(4))
	_, oobn, _, _, err := uc.ReadMsgUnix(buf, oob)
	if err != nil {
		return -1, err
	}
	msgs, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil {
		return -1, err
	}
	for _, m := range msgs {
		fds, err := unix.ParseUnixRights(&m)
		if err == nil && len(fds) > 0 {
			// gvisor polls the device and expects a non-blocking fd.
			_ = syscall.SetNonblock(fds[0], true)
			return fds[0], nil
		}
	}
	return -1, errors.New("no file descriptor received")
}
