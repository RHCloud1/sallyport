package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/RHCloud1/sallyport/internal/door"
	"github.com/RHCloud1/sallyport/internal/link"
	"github.com/RHCloud1/sallyport/internal/server"
)

// runGencert writes cert.pem and key.pem for host into dir and prints the
// certificate's pin, for servers without a CA-signed certificate.
func runGencert(args []string) {
	fs := flag.NewFlagSet("gencert", flag.ExitOnError)
	host := fs.String("host", "", "domain or IP the certificate is for")
	dir := fs.String("dir", ".", "output directory")
	fs.Parse(args)
	need(*host)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: *host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(20, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(*host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{*host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		log.Fatal(err)
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		log.Fatal(err)
	}
	write := func(name, typ string, b []byte, mode os.FileMode) {
		p := filepath.Join(*dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}), mode); err != nil {
			log.Fatal(err)
		}
	}
	write("cert.pem", "CERTIFICATE", der, 0o644)
	write("key.pem", "PRIVATE KEY", kb, 0o600)
	fmt.Println(pinOf(der))
}

func runPin(args []string) {
	fs := flag.NewFlagSet("pin", flag.ExitOnError)
	path := fs.String("cert", "", "PEM certificate")
	fs.Parse(args)
	need(*path)
	b, err := os.ReadFile(*path)
	if err != nil {
		log.Fatal(err)
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		log.Fatal("no PEM certificate in ", *path)
	}
	fmt.Println(pinOf(blk.Bytes))
}

func pinOf(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// runUser edits the users of a server config. The running server picks the
// change up on reload (systemctl reload sallyport).
func runUser(args []string) {
	if len(args) < 1 {
		fail()
	}
	op := args[0]
	fs := flag.NewFlagSet("user", flag.ExitOnError)
	path := fs.String("c", "/etc/sallyport/server.json", "server config")
	// Accept the name before or after the flags.
	var names []string
	rest := args[1:]
	for len(rest) > 0 {
		fs.Parse(rest)
		rest = fs.Args()
		if len(rest) > 0 {
			names = append(names, rest[0])
			rest = rest[1:]
		}
	}
	cfg, err := server.ReadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	switch op {
	case "list":
		for _, u := range cfg.Users {
			fmt.Println(u.Name)
		}
		return
	case "add":
		need(names...)
		if len(names) != 1 {
			fail()
		}
		if slices.ContainsFunc(cfg.Users, func(u server.User) bool { return u.Name == names[0] }) {
			log.Fatalf("user %s already exists", names[0])
		}
		cfg.Users = append(cfg.Users, server.User{Name: names[0], Key: door.NewKey().String()})
	case "del":
		if len(names) != 1 {
			fail()
		}
		n := len(cfg.Users)
		cfg.Users = slices.DeleteFunc(cfg.Users, func(u server.User) bool { return u.Name == names[0] })
		if len(cfg.Users) == n {
			log.Fatalf("no user %s", names[0])
		}
	default:
		fail()
	}
	if err := server.WriteConfig(*path, cfg); err != nil {
		log.Fatal(err)
	}
	if op == "add" {
		if s, err := shareLink(cfg, cfg.Users[len(cfg.Users)-1]); err == nil {
			fmt.Println(s)
		}
	}
}

func runLink(args []string) {
	fs := flag.NewFlagSet("link", flag.ExitOnError)
	path := fs.String("c", "/etc/sallyport/server.json", "server config")
	fs.Parse(args)
	cfg, err := server.ReadConfig(*path)
	if err != nil {
		log.Fatal(err)
	}
	want := fs.Args()
	found := false
	for _, u := range cfg.Users {
		if len(want) > 0 && !slices.Contains(want, u.Name) {
			continue
		}
		s, err := shareLink(cfg, u)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s\n%s\n\n", u.Name, s)
		found = true
	}
	if !found {
		log.Fatal("no matching users")
	}
}

func shareLink(cfg *server.Config, u server.User) (string, error) {
	sh := cfg.Share
	if sh == nil || sh.Server == "" {
		return "", errors.New(`the config has no "share" section; add {"share": {"server": "<domain or IP>", "port": 443}}`)
	}
	l := link.Link{
		Name:      u.Name,
		Server:    sh.Server,
		Port:      sh.Port,
		Key:       u.Key,
		Door:      cfg.Door,
		Pin:       sh.Pin,
		Endpoints: sh.Endpoints,
	}
	if sh.Name != "" {
		l.Name = sh.Name + "-" + u.Name
	}
	return l.String(), nil
}
