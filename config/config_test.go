package config

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/komuw/ong/internal/clientip"
	"github.com/komuw/ong/internal/tst"
	"github.com/komuw/ong/log"
	"go.akshayshah.org/attest"
	"go.uber.org/goleak"
)

func TestMain(m *testing.M) {
	// call flag.Parse() here if TestMain uses flags
	goleak.VerifyTestMain(m)
}

func validOpts(t *testing.T) Opts {
	t.Helper()

	l := log.New(context.Background(), &bytes.Buffer{}, 500)
	return New(
		// The domain where our application will be available on.
		"example.com",
		// The https port that our application will be listening on.
		443,
		// Logger.
		l,
		// The security key to use for securing signed data.
		"super-h@rd-Pas1word",
		// In this case, the actual client IP address is fetched from the given http header.
		SingleIpStrategy("CF-Connecting-IP"),
		// function to use for logging in middlewares.
		func(r http.Request, response http.Header, statusCode int, fields []any) {
			reqL := log.WithID(r.Context(), l)
			reqL.Info("request-and-response", fields...)
		},
		// If a particular IP address sends more than 13 requests per second, throttle requests from that IP.
		13.0,
		// Sample response latencies over a 5 minute window to determine if to loadshed.
		5*time.Minute,
		// If the number of responses in the last 5minutes is less than 10, do not make a loadshed determination.
		10,
		// If the 83rd percentile response latencies, over the last 5minutes is more than 200ms, then start loadshedding.
		200*time.Millisecond,
		// We check for loadshed breach at the 83 percentile
		83,
		DefaultCSPPolicy,
		// Allow access from these origins for CORs.
		[]string{"http://example.net", "https://example.org"},
		// Allow only GET and POST for CORs.
		[]string{"GET", "POST"},
		// Allow all http headers for CORs.
		[]string{"*"},
		// Do not allow requests to include user credentials like cookies, HTTP authentication or client side SSL certificates
		false,
		// Cache CORs preflight requests for 1day.
		24*time.Hour,
		// Trust non-safe requests from this origin.
		[]string{"https://trusted.example.com"},
		// Expire session cookie after 6hours.
		6*time.Hour,
		// Use a given header to try and mitigate against replay-attacks.
		func(r http.Request) string { return r.Header.Get("Anti-Replay") },
		//
		// The maximum size in bytes for incoming request bodies.
		2*1024*1024,
		// Log level of the logger that will be passed into [http.Server.ErrorLog]
		slog.LevelError,
		// Read header, Read, Write, Idle timeouts respectively.
		1*time.Second,
		2*time.Second,
		4*time.Second,
		4*time.Minute,
		// The duration to wait for after receiving a shutdown signal and actually starting to shutdown the server.
		17*time.Second,
		// Tls certificate and key. This are set to empty string since we wont be using them.
		"",
		"",
		// Email address to use when procuring TLS certificates from an ACME authority.
		"my-acme@example.com",
		// The hosts that we will allow to fetch certificates for.
		[]string{"api.example.com", "example.com"},
		// The ACME certificate authority to use.
		"https://acme-staging-v02.api.letsencrypt.org/directory",
		// [x509.CertPool], that will be used to verify client certificates
		nil,
	)
}

func TestNewMiddlewareOpts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		opt    func() middlewareOpts
		assert func(middlewareOpts)
	}{
		{
			name: "nil CSP policy uses default",
			opt: func() middlewareOpts {
				opt := validOpts(t)
				opt.middlewareOpts.CSPPolicy = nil
				return opt.middlewareOpts
			},
			assert: func(o middlewareOpts) {
				domain := "example.com"
				nonce := "nonce"
				attest.Equal(t, o.CSPPolicy(domain, nonce), DefaultCSPPolicy(domain, nonce))
			},
		},
		{
			name: "custom CSP policy",
			opt: func() middlewareOpts {
				opt := validOpts(t)
				opt.middlewareOpts.CSPPolicy = func(domain, nonce string) string {
					return domain + nonce
				}
				return opt.middlewareOpts
			},
			assert: func(o middlewareOpts) {
				attest.Equal(t, o.CSPPolicy("example.com", "nonce"), "example.comnonce")
			},
		},
		{
			name: "zero cache duration",
			opt: func() middlewareOpts {
				opt := validOpts(t)
				opt.middlewareOpts.CorsCacheDuration = 0 * time.Second
				return opt.middlewareOpts
			},
			assert: func(o middlewareOpts) { attest.Equal(t, o.CorsCacheDuration, 0) },
		},
		{
			name: "less than zero cache duration",
			opt: func() middlewareOpts {
				opt := validOpts(t)
				opt.middlewareOpts.CorsCacheDuration = 100 * time.Millisecond
				return opt.middlewareOpts
			},
			assert: func(o middlewareOpts) { attest.Equal(t, o.CorsCacheDuration, DefaultCorsCacheDuration) },
		},
		{
			name: "greater than zero cache duration",
			opt: func() middlewareOpts {
				opt := validOpts(t)
				opt.middlewareOpts.CorsCacheDuration = 372 * time.Hour
				return opt.middlewareOpts
			},
			assert: func(o middlewareOpts) { attest.Equal(t, o.CorsCacheDuration, 372*time.Hour) },
		},
		{
			name: "trusted CSRF origins are preserved",
			opt: func() middlewareOpts {
				return validOpts(t).middlewareOpts
			},
			assert: func(o middlewareOpts) {
				attest.Equal(t, o.TrustedCsrfOrigins, []string{"https://trusted.example.com"})
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opt := tt.opt()
			o, err := newMiddlewareOpts(
				opt.Domain,
				opt.HttpsPort,
				slog.Default(),
				string(opt.SecretKey),
				opt.ClientIpStrategy,
				nil,
				opt.RateLimit,
				opt.LoadShedSamplingPeriod,
				opt.LoadShedMinSampleSize,
				opt.LoadShedBreachLatency,
				opt.LoadShedPercentile,
				opt.CSPPolicy,
				opt.AllowedOrigins,
				opt.AllowedMethods,
				opt.AllowedHeaders,
				opt.AllowCredentials,
				opt.CorsCacheDuration,
				opt.TrustedCsrfOrigins,
				opt.SessionCookieDuration,
				opt.SessionAntiReplayFunc,
			)
			attest.Ok(t, err)
			tt.assert(o)
		})
	}
}

func TestNewMiddlewareOptsLoadShedPercentile(t *testing.T) {
	t.Parallel()

	opt := validOpts(t).middlewareOpts
	_, err := newMiddlewareOpts(
		opt.Domain,
		opt.HttpsPort,
		slog.Default(),
		string(opt.SecretKey),
		opt.ClientIpStrategy,
		nil,
		opt.RateLimit,
		opt.LoadShedSamplingPeriod,
		opt.LoadShedMinSampleSize,
		opt.LoadShedBreachLatency,
		101,
		opt.CSPPolicy,
		opt.AllowedOrigins,
		opt.AllowedMethods,
		opt.AllowedHeaders,
		opt.AllowCredentials,
		opt.CorsCacheDuration,
		opt.TrustedCsrfOrigins,
		opt.SessionCookieDuration,
		opt.SessionAntiReplayFunc,
	)
	attest.Error(t, err)
	attest.Subsequence(t, err.Error(), "loadShedPercentile should be in the range 0 to 100")
}

func TestNewMiddlewareOptsDomain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		domain    string
		expectErr bool
	}{
		// Some of them are taken from; https://github.com/golang/go/blob/go1.20.5/src/net/dnsname_test.go#L19-L34
		{
			name:      "good domain",
			domain:    "localhost",
			expectErr: false,
		},
		{
			name:      "good domain B",
			domain:    "foo.com",
			expectErr: false,
		},
		{
			name:      "good domain C",
			domain:    "bar.foo.com",
			expectErr: false,
		},
		{
			name:      "bad domain",
			domain:    "a.b-.com",
			expectErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.expectErr {
				_, err := newMiddlewareOpts(
					tt.domain,
					443,
					slog.Default(),
					tst.SecretKey(),
					clientip.DirectIpStrategy,
					nil,
					DefaultRateLimit,
					DefaultLoadShedSamplingPeriod,
					DefaultLoadShedMinSampleSize,
					DefaultLoadShedBreachLatency,
					DefaultLoadShedPercentile,
					DefaultCSPPolicy,
					nil,
					nil,
					nil,
					false,
					DefaultCorsCacheDuration,
					nil,
					DefaultSessionCookieDuration,
					DefaultSessionAntiReplayFunc,
				)
				attest.Error(t, err)
			} else {
				_, err := newMiddlewareOpts(
					tt.domain,
					443,
					slog.Default(),
					tst.SecretKey(),
					clientip.DirectIpStrategy,
					nil,
					DefaultRateLimit,
					DefaultLoadShedSamplingPeriod,
					DefaultLoadShedMinSampleSize,
					DefaultLoadShedBreachLatency,
					DefaultLoadShedPercentile,
					DefaultCSPPolicy,
					nil,
					nil,
					nil,
					false,
					DefaultCorsCacheDuration,
					nil,
					DefaultSessionCookieDuration,
					DefaultSessionAntiReplayFunc,
				)
				attest.Ok(t, err)
			}
		})
	}
}

func TestWithCSPPolicy(t *testing.T) {
	t.Parallel()

	domain := "example.com"
	nonce := "nonce"
	o := validOpts(t)
	custom := o.WithCSPPolicy(func(domain, nonce string) string {
		return domain + nonce
	})

	attest.Equal(t, custom.CSPPolicy(domain, nonce), domain+nonce)
	attest.Equal(t, o.CSPPolicy(domain, nonce), DefaultCSPPolicy(domain, nonce))

	withDefault := custom.WithCSPPolicy(nil)
	attest.Equal(t, withDefault.CSPPolicy(domain, nonce), DefaultCSPPolicy(domain, nonce))
}

func TestOpts(t *testing.T) {
	t.Parallel()

	t.Run("default DevOpts", func(t *testing.T) {
		t.Parallel()

		l := log.New(context.Background(), &bytes.Buffer{}, 500)
		got := DevOpts(l, tst.SecretKey())

		want := Opts{
			Domain:                 "localhost",
			HttpsPort:              65081,
			SecretKey:              secureKey(tst.SecretKey()),
			ClientIpStrategy:       clientip.DirectIpStrategy,
			LogFunc:                nil,
			RateLimit:              DefaultRateLimit,
			LoadShedSamplingPeriod: DefaultLoadShedSamplingPeriod,
			LoadShedMinSampleSize:  DefaultLoadShedMinSampleSize,
			LoadShedBreachLatency:  DefaultLoadShedBreachLatency,
			LoadShedPercentile:     DefaultLoadShedPercentile,
			CSPPolicy:              DefaultCSPPolicy,
			AllowedOrigins:         []string{},
			AllowedMethods:         []string{},
			AllowedHeaders:         []string{},
			CorsCacheDuration:      DefaultCorsCacheDuration,
			TrustedCsrfOrigins:     nil,
			SessionCookieDuration:  DefaultSessionCookieDuration,
			SessionAntiReplayFunc:  DefaultSessionAntiReplayFunc,

			httpsPort:         65081,
			MaxBodyBytes:      DefaultMaxBodyBytes,
			ServerLogLevel:    DefaultServerLogLevel,
			ReadHeaderTimeout: 1 * time.Second,
			ReadTimeout:       2 * time.Second,
			WriteTimeout:      3 * time.Second,
			IdleTimeout:       113 * time.Second,
			DrainDuration:     DefaultDrainDuration,
			Tls: tlsOpts{
				CertFile:              "/tmp/ong_dev_certificate.pem",
				KeyFile:               "/tmp/ong_dev_key.pem",
				AcmeEmail:             "",
				TlsHosts:              []string{"localhost"},
				AcmeDirectoryUrl:      "",
				ClientCertificatePool: nil,
			},
			Host:          "127.0.0.1",
			ServerPort:    ":65081",
			ServerAddress: "127.0.0.1:65081",
			Network:       "tcp",
			HttpPort:      ":65080",
		}

		attest.Equal(t, got, want)

		attest.Subsequence(t, got.SecretKey.String(), "REDACTED")
		attest.Subsequence(t, got.String(), "REDACTED")
		attest.Subsequence(t, got.GoString(), "REDACTED")
	})

	// t.Run("with opts", func(t *testing.T) {
	// 	t.Parallel()
	// })
}

func TestOptsClientIpStrategy(t *testing.T) {
	t.Parallel()

	l := log.New(t.Context(), &bytes.Buffer{}, 500)
	domain := "example.com"
	secretKey := tst.SecretKey()

	tests := []struct {
		name string
		opts func(clientIpStrategy ClientIpStrategy) Opts
	}{
		{
			name: "WithOpts",
			opts: func(clientIpStrategy ClientIpStrategy) Opts {
				return WithOpts(domain, 65081, secretKey, clientIpStrategy, l)
			},
		},
		{
			name: "CertOpts",
			opts: func(clientIpStrategy ClientIpStrategy) Opts {
				return CertOpts(domain, secretKey, clientIpStrategy, l, "cert.pem", "key.pem", nil)
			},
		},
		{
			name: "AcmeOpts",
			opts: func(clientIpStrategy ClientIpStrategy) Opts {
				return AcmeOpts(domain, secretKey, clientIpStrategy, l, "hey@example.com", nil, LetsEncryptStagingUrl)
			},
		},
		{
			name: "LetsEncryptOpts",
			opts: func(clientIpStrategy ClientIpStrategy) Opts {
				return LetsEncryptOpts(domain, secretKey, clientIpStrategy, l, "hey@example.com", nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, clientIpStrategy := range []ClientIpStrategy{
				DirectIpStrategy,
				RightIpStrategy,
				SingleIpStrategy("CF-Connecting-IP"),
			} {
				attest.Equal(t, tt.opts(clientIpStrategy).ClientIpStrategy, clientIpStrategy)
			}
		})
	}
}

func TestOptsEqualReadTimeout(t *testing.T) {
	t.Parallel()

	a := validOpts(t)
	b := a
	attest.True(t, a.Equal(b))

	b.ReadTimeout = a.ReadTimeout + time.Second
	attest.False(t, a.Equal(b))
}
