// Package link is the share link that carries a whole client setup:
//
//	sallyport://KEY@HOST:PORT?door=/api/sync/&pin=HEX&ep=IP,IP&du=USER&dp=PASS#NAME
//
// KEY is the user key in unpadded base64url. pin is the SHA-256 of the
// server's certificate, for servers with a self-signed one. ep lists
// addresses to connect to instead of resolving HOST (Cloudflare IPs), and
// du/dp are the decoy drive login. Only KEY and HOST are required.
package link

import (
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/RHCloud1/sallyport/internal/door"
)

const Scheme = "sallyport"

type Link struct {
	Name      string
	Server    string
	Port      int
	Key       string // standard base64, as in the config files
	Door      string
	Pin       string
	Endpoints []string
	DriveUser string
	DrivePass string
}

func Parse(s string) (*Link, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return nil, err
	}
	if u.Scheme != Scheme {
		return nil, errors.New("not a sallyport:// link")
	}
	if u.User == nil {
		return nil, errors.New("link has no key")
	}
	k, err := door.ParseKey(u.User.Username())
	if err != nil {
		return nil, err
	}
	l := &Link{Name: u.Fragment, Server: u.Hostname(), Port: 443, Key: k.String()}
	if l.Server == "" {
		return nil, errors.New("link has no server")
	}
	if p := u.Port(); p != "" {
		if l.Port, err = strconv.Atoi(p); err != nil || l.Port <= 0 || l.Port > 65535 {
			return nil, errors.New("bad port in link")
		}
	}
	q := u.Query()
	l.Door = q.Get("door")
	l.Pin = strings.ToLower(strings.ReplaceAll(q.Get("pin"), ":", ""))
	if ep := q.Get("ep"); ep != "" {
		l.Endpoints = strings.Split(ep, ",")
	}
	l.DriveUser, l.DrivePass = q.Get("du"), q.Get("dp")
	return l, nil
}

func (l *Link) String() string {
	k, _ := door.ParseKey(l.Key)
	u := url.URL{
		Scheme:   Scheme,
		User:     url.User(base64.RawURLEncoding.EncodeToString(k[:])),
		Host:     l.Server,
		Fragment: l.Name,
	}
	if l.Port != 0 && l.Port != 443 {
		u.Host = net.JoinHostPort(l.Server, strconv.Itoa(l.Port))
	} else if strings.Contains(l.Server, ":") {
		u.Host = "[" + l.Server + "]"
	}
	q := url.Values{}
	if l.Door != "" && l.Door != door.DefaultPath {
		q.Set("door", l.Door)
	}
	if l.Pin != "" {
		q.Set("pin", l.Pin)
	}
	if len(l.Endpoints) > 0 {
		q.Set("ep", strings.Join(l.Endpoints, ","))
	}
	if l.DriveUser != "" {
		q.Set("du", l.DriveUser)
		q.Set("dp", l.DrivePass)
	}
	u.RawQuery = q.Encode()
	return u.String()
}
