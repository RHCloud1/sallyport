package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/RHCloud1/sallyport/internal/client"
	"github.com/RHCloud1/sallyport/internal/door"
	"github.com/RHCloud1/sallyport/internal/server"
)

var version = "dev"

const usage = `usage:
  sallyport server -c server.json      run the site and tunnel endpoint
  sallyport client -c client.json      run the local SOCKS5/HTTP proxy
  sallyport client -link sallyport://... [-mode rule] [-listen 127.0.0.1:1080] [-brutal 50]
  sallyport genkey                     print a new user key
  sallyport gencert -host H -dir D     write a self-signed certificate, print its pin
  sallyport pin -cert cert.pem         print a certificate's pin
  sallyport user add|del|list NAME -c server.json
  sallyport link -c server.json [NAME...]   print share links
  sallyport version

The server reloads its config on SIGHUP (users, the proxy switch, logging,
certificate).`

func main() {
	log.SetFlags(log.LstdFlags)
	if len(os.Args) < 2 {
		fail()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "server":
		fs := flag.NewFlagSet("server", flag.ExitOnError)
		path := fs.String("c", "", "config file")
		fs.Parse(args)
		need(*path)
		runServer(*path)
	case "client":
		runClient(args)
	case "genkey":
		fmt.Println(door.NewKey())
	case "gencert":
		runGencert(args)
	case "pin":
		runPin(args)
	case "user":
		runUser(args)
	case "link":
		runLink(args)
	case "version":
		fmt.Println(version)
	default:
		if !runPlatform(os.Args[1], args) {
			fail()
		}
	}
}

func fail() {
	fmt.Fprintln(os.Stderr, usage)
	os.Exit(2)
}

func need(values ...string) {
	for _, v := range values {
		if v == "" {
			fail()
		}
	}
}

func runServer(path string) {
	s, err := server.New(path)
	if err != nil {
		log.Fatal(err)
	}
	hup := make(chan os.Signal, 1)
	notifyReload(hup)
	go func() {
		for range hup {
			if err := s.Reload(); err != nil {
				log.Printf("reload failed, keeping the old config: %v", err)
			}
		}
	}()
	log.Fatal(s.ListenAndServe())
}

func runClient(args []string) {
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	path := fs.String("c", "", "config file")
	link := fs.String("link", "", "share link, instead of -c")
	mode := fs.String("mode", "", "global or rule (overrides the config)")
	listen := fs.String("listen", "", "local proxy address (overrides the config)")
	brutal := fs.Int("brutal", -1, "download Mbps for TCP Brutal, 0 off (overrides the config)")
	fs.Parse(args)
	var cfg *client.Config
	var err error
	switch {
	case *path != "":
		cfg, err = client.LoadConfig(*path)
	case *link != "":
		cfg, err = client.FromLink(*link)
	default:
		fail()
	}
	if err != nil {
		log.Fatal(err)
	}
	if *mode != "" {
		cfg.Mode = *mode
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *brutal >= 0 {
		cfg.BrutalMbps = *brutal
	}
	if err := cfg.Normalize(); err != nil {
		log.Fatal(err)
	}
	c, err := client.New(cfg)
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := c.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
