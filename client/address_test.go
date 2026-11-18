package client

import (
	"strings"
	"testing"

	"go.akshayshah.org/attest"
)

func TestIsSafeAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		address  string
		wantSafe bool
	}{
		{name: "public IPv4", address: "8.8.8.8:443", wantSafe: true},
		{name: "public IPv4 before shared space", address: "100.63.255.255:80", wantSafe: true},
		{name: "public IPv4 after shared space", address: "100.128.0.0:80", wantSafe: true},
		{name: "public IPv6", address: "[2606:4700:4700::1111]:443", wantSafe: true},
		{name: "public IPv6 after IETF assignments", address: "[2001:200::1]:443", wantSafe: true},
		{name: "IPv4-mapped public address", address: "[::ffff:8.8.8.8]:443", wantSafe: true},
		{name: "IPv4 unspecified", address: "0.0.0.0:80"},
		{name: "IPv4 current network", address: "0.1.2.3:80"},
		{name: "IPv4 private 10", address: "10.0.0.1:80"},
		{name: "IPv4 shared space start", address: "100.64.0.0:80"},
		{name: "IPv4 shared space end", address: "100.127.255.255:80"},
		{name: "IPv4 loopback", address: "127.0.0.1:80"},
		{name: "IPv4 link-local", address: "169.254.169.254:80"},
		{name: "IPv4 private 172", address: "172.16.0.1:80"},
		{name: "IPv4 IETF assignments", address: "192.0.0.9:80"},
		{name: "IPv4 documentation one", address: "192.0.2.1:80"},
		{name: "IPv4 AS112", address: "192.31.196.1:80"},
		{name: "IPv4 AMT", address: "192.52.193.1:80"},
		{name: "IPv4 6to4 relay", address: "192.88.99.1:80"},
		{name: "IPv4 private 192", address: "192.168.0.1:80"},
		{name: "IPv4 direct delegation AS112", address: "192.175.48.1:80"},
		{name: "IPv4 benchmarking", address: "198.18.0.1:80"},
		{name: "IPv4 documentation two", address: "198.51.100.1:80"},
		{name: "IPv4 documentation three", address: "203.0.113.1:80"},
		{name: "IPv4 multicast", address: "224.0.0.1:80"},
		{name: "IPv4 reserved", address: "240.0.0.1:80"},
		{name: "IPv4 broadcast", address: "255.255.255.255:80"},
		{name: "IPv6 unspecified", address: "[::]:80"},
		{name: "IPv6 loopback", address: "[::1]:80"},
		{name: "IPv4-compatible IPv6", address: "[::7f00:1]:80"},
		{name: "IPv4-mapped private address", address: "[::ffff:127.0.0.1]:80"},
		{name: "IPv4-translated IPv6", address: "[::ffff:0:7f00:1]:80"},
		{name: "IPv6 NAT64 well-known", address: "[64:ff9b::7f00:1]:80"},
		{name: "IPv6 NAT64 local-use", address: "[64:ff9b:1::7f00:1]:80"},
		{name: "IPv6 discard-only", address: "[100::1]:80"},
		{name: "IPv6 dummy prefix", address: "[100:0:0:1::1]:80"},
		{name: "IPv6 IETF assignments", address: "[2001:30::1]:80"},
		{name: "IPv6 documentation", address: "[2001:db8::1]:80"},
		{name: "IPv6 6to4", address: "[2002:7f00:1::]:80"},
		{name: "IPv6 direct delegation AS112", address: "[2620:4f:8000::1]:80"},
		{name: "IPv6 documentation two", address: "[3fff::1]:80"},
		{name: "IPv6 segment routing", address: "[5f00::1]:80"},
		{name: "IPv6 unique local", address: "[fc00::1]:80"},
		{name: "IPv6 link-local", address: "[fe80::1]:80"},
		{name: "IPv6 site-local", address: "[fec0::1]:80"},
		{name: "IPv6 multicast", address: "[ff02::1]:80"},
		{name: "IPv6 outside allocated global unicast", address: "[4000::1]:80"},
		{name: "IPv6 zone", address: "[2606:4700:4700::1111%eth0]:443"},
		{name: "missing port", address: "8.8.8.8"},
		{name: "hostname", address: "example.com:80"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := isSafeAddress(tt.address)
			if tt.wantSafe {
				attest.Ok(t, err)
				return
			}

			attest.Error(t, err)
			attest.True(t, strings.Contains(err.Error(), errPrefix))
		})
	}
}
