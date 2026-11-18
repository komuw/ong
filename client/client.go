// Package client provides a HTTP client implementation.
// This client is opinionated and comes with good defaults.
package client

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"

	"github.com/komuw/ong/internal/octx"
	"github.com/komuw/ong/log"
)

const (
	logIDHeader = string(octx.LogCtxKey)
	errPrefix   = "ong/client:"
	// The wikipedia monitoring dashboards are public: https://grafana.wikimedia.org/?orgId=1
	// In there we can see that the p95 response times for http GET requests is ~700ms: https://grafana.wikimedia.org/d/RIA1lzDZk/application-servers-red?orgId=1
	// and the p95 response times for http POST requests is ~3seconds:
	// Thus, we set the timeout to be twice that.
	defaultTimeout = 2 * 3 * time.Second
)

var publicIPv6Prefix = netip.MustParsePrefix("2000::/3") //nolint:gochecknoglobals

// Sources:
//   - https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml
//   - https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry.xhtml
var nonPublicAddressPrefixes = [...]netip.Prefix{ //nolint:gochecknoglobals
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.31.196.0/24"),
	netip.MustParsePrefix("192.52.193.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.175.48.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("100:0:0:1::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2620:4f:8000::/48"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("fec0::/10"),
	netip.MustParsePrefix("ff00::/8"),
}

// Some of the code here is inspired by(or taken from):
//   (a) https://www.agwa.name/blog/post/preventing_server_side_request_forgery_in_golang whose license(CC0 Public Domain) can be found here: https://creativecommons.org/publicdomain/zero/1.0
//   (b) https://www.agwa.name/blog/post/preventing_server_side_request_forgery_in_golang/media/ipaddress.go
//   (c) https://dropbox.tech/security/bug-bounty-program-ssrf-attack
// as of 9th/september/2022
//

// Safe creates a http client that has some good defaults & is safe from server-side request forgery (SSRF).
// It also logs requests and responses using [log.Logger]
// The timeout is optional.
//
// Safe uses [http.ProxyFromEnvironment]. When a proxy is configured, the SSRF address checks validate
// the proxy address instead of the request destination. Use only a trusted proxy that applies an
// equivalent destination policy.
func Safe(l *slog.Logger, timeout ...time.Duration) *http.Client {
	t := defaultTimeout
	if len(timeout) > 0 {
		t = timeout[0]
	}
	return new(true, t, l)
}

// Unsafe creates a http client that has some good defaults & is NOT safe from server-side request forgery (SSRF).
// It also logs requests and responses using [log.Logger]
// The timeout is optional
func Unsafe(l *slog.Logger, timeout ...time.Duration) *http.Client {
	t := defaultTimeout
	if len(timeout) > 0 {
		t = timeout[0]
	}
	return new(false, t, l)
}

// new creates a client. Use [Safe] or [Unsafe] instead.
func new(ssrfSafe bool, timeout time.Duration, l *slog.Logger) *http.Client {
	dialer := &net.Dialer{
		// Using Dialer.ControlContext instead of Dialer.Control allows;
		// - propagation of logging contexts, metric context or other metadata down to the callback.
		// - cancellation if the callback potentially does I/O.
		//
		// ControlContext validates each resolved address after creating the socket and before dialing it.
		ControlContext: ssrfSocketControl(ssrfSafe),
		// see: net.DefaultResolver
		Resolver: &net.Resolver{
			// Prefer Go's built-in DNS resolver.
			PreferGo: true,
		},
		// Timeout is the maximum amount of time a dial will wait for a connect to complete.
		// The timeout and keep-alive in the default http.DefaultTransport are 30seconds.
		// see; http.DefaultTransport
		Timeout: timeout,
		// KeepAlive is interval between keep-alive probes.
		KeepAlive: 3 * timeout,
	}

	transport := &http.Transport{
		// see: http.DefaultTransport
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       5 * timeout,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: (timeout / 5),
	}

	lr := &loggingRT{transport, l}

	return &http.Client{
		Transport: lr,
		Timeout:   timeout,
	}
}

// loggingRT is a [http.RoundTripper] that logs requests and responses.
type loggingRT struct {
	*http.Transport
	l *slog.Logger
}

func (lr *loggingRT) RoundTrip(req *http.Request) (res *http.Response, err error) {
	ctx := req.Context()
	start := time.Now()
	defer func() {
		msg := "http_client"
		flds := []any{
			"method", req.Method,
			"url", req.URL.Redacted(),
			"durationMS", time.Since(start).Milliseconds(),
		}

		if err != nil {
			extra := []any{"err", err}
			flds = append(flds, extra...)
			lr.l.ErrorContext(ctx, msg, flds...)
		} else {
			extra := []any{
				"code", res.StatusCode,
				"status", res.Status,
			}
			flds = append(flds, extra...)
			lr.l.InfoContext(ctx, msg, flds...)
		}
	}()

	req.Header.Set(logIDHeader, log.GetId(ctx))

	return lr.Transport.RoundTrip(req)
}

func ssrfSocketControl(ssrfSafe bool) func(ctx context.Context, network, address string, c syscall.RawConn) error {
	if !ssrfSafe {
		return nil
	}

	return func(ctx context.Context, network, address string, c syscall.RawConn) error {
		if !(network == "tcp4" || network == "tcp6") {
			return fmt.Errorf("%s %s is not a safe network type", errPrefix, network)
		}

		if err := isSafeAddress(address); err != nil {
			return err
		}

		return nil
	}
}

func isSafeAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("%s split address %q: %w", errPrefix, address, err)
	}

	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%s parse address %q: %w", errPrefix, host, err)
	}

	if !isPublicAddress(addr) {
		return fmt.Errorf("%s address %s is not public", errPrefix, addr)
	}

	return nil
}

func isPublicAddress(addr netip.Addr) bool {
	if addr.Zone() != "" {
		return false
	}

	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	if addr.Is6() && !publicIPv6Prefix.Contains(addr) {
		return false
	}

	for _, prefix := range nonPublicAddressPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}

	return true
}
