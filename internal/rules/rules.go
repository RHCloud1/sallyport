// Package rules decides, in rule mode, which destinations go direct: China
// domains and addresses from the bundled lists, plus the local network.
// Everything else goes through the tunnel.
package rules

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"net/netip"
	"sort"
	"strings"
	"sync"
)

//go:embed data/cn_domains.gz
var domainData []byte

//go:embed data/cn_ip.gz
var ipData []byte

type lists struct {
	suffix map[string]struct{} // the domain and all its subdomains
	full   map[string]struct{} // exactly this name
	v4, v6 []netip.Prefix      // sorted by address
}

var (
	once   sync.Once
	loaded lists
)

// Load parses the lists; it is called on first use and takes ~100 ms, so a
// client in rule mode may call it early.
func Load() { once.Do(func() { loaded = parse() }) }

func parse() lists {
	l := lists{suffix: make(map[string]struct{}, 110000), full: map[string]struct{}{}}
	eachLine(domainData, func(s string) {
		if name, ok := strings.CutPrefix(s, "full:"); ok {
			l.full[strings.ToLower(name)] = struct{}{}
		} else if !strings.Contains(s, ":") {
			l.suffix[strings.ToLower(s)] = struct{}{}
		}
	})
	l.suffix["cn"] = struct{}{}
	eachLine(ipData, func(s string) {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return
		}
		p = p.Masked()
		if p.Addr().Is4() {
			l.v4 = append(l.v4, p)
		} else {
			l.v6 = append(l.v6, p)
		}
	})
	for _, s := range []([]netip.Prefix){l.v4, l.v6} {
		sort.Slice(s, func(i, j int) bool { return s[i].Addr().Less(s[j].Addr()) })
	}
	return l
}

func eachLine(gz []byte, fn func(string)) {
	r, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		if s := strings.TrimSpace(sc.Text()); s != "" && s[0] != '#' {
			fn(s)
		}
	}
}

// DirectHost reports whether host (a domain name or an address) goes direct.
func DirectHost(host string) bool {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return DirectIP(ip)
	}
	return DirectDomain(host)
}

// DirectDomain reports whether name is a China or local domain.
func DirectDomain(name string) bool {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "localhost" || strings.HasSuffix(name, ".local") || strings.HasSuffix(name, ".lan") ||
		!strings.Contains(name, ".") {
		return true
	}
	Load()
	if _, ok := loaded.full[name]; ok {
		return true
	}
	for s := name; ; {
		if _, ok := loaded.suffix[s]; ok {
			return true
		}
		i := strings.IndexByte(s, '.')
		if i < 0 {
			return false
		}
		s = s[i+1:]
	}
}

// DirectIP reports whether ip is in China or on the local network.
func DirectIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if Local(ip) {
		return true
	}
	Load()
	list := loaded.v6
	if ip.Is4() {
		list = loaded.v4
	}
	// The last prefix starting at or before ip is the only one that can
	// hold it; the lists have no nested entries.
	i := sort.Search(len(list), func(i int) bool { return ip.Less(list[i].Addr()) })
	return i > 0 && list[i-1].Contains(ip)
}

// Local reports addresses that never leave the local network.
func Local(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() ||
		ip.IsMulticast() || netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
}
