package rules

import (
	"net/netip"
	"testing"
)

func TestDirect(t *testing.T) {
	for host, want := range map[string]bool{
		"www.baidu.com":   true,
		"BAIDU.COM.":      true,
		"news.qq.com":     true,
		"gov.cn":          true,
		"example.cn":      true,
		"www.google.com":  false,
		"github.com":      false,
		"router.lan":      true,
		"localhost":       true,
		"114.114.114.114": true,
		"223.5.5.5":       true,
		"8.8.8.8":         false,
		"1.1.1.1":         false,
		"192.168.1.1":     true,
		"[::1]":           true,
		"2400:3200::1":    true, // AliDNS
		"2001:4860::8888": false,
	} {
		if got := DirectHost(host); got != want {
			t.Errorf("DirectHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestNoNestedPrefixes(t *testing.T) {
	Load()
	for _, list := range [][]netip.Prefix{loaded.v4, loaded.v6} {
		for i := 1; i < len(list); i++ {
			if list[i-1].Overlaps(list[i]) {
				t.Fatalf("%v overlaps %v", list[i-1], list[i])
			}
		}
	}
}

func BenchmarkLoad(b *testing.B) {
	for range b.N {
		parse()
	}
}
