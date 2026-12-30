// Package config provides various parameters(configuration optionals) that can be used to configure ong.
package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/komuw/ong/cry"
	"github.com/komuw/ong/internal/acme"
	"github.com/komuw/ong/internal/clientip"
)

// CSPPolicyFunc returns the complete Content-Security-Policy value for a domain and request nonce.
// It must be safe for concurrent use. The function must add the nonce to each directive that needs it.
type CSPPolicyFunc func(domain, nonce string) string

// DefaultCSPPolicy returns the default Content-Security-Policy value.
func DefaultCSPPolicy(domain, nonce string) string {
	// This csp only permitts content from:
	// - the document's origin(and subdomains)
	// - images may load from anywhere
	// - media is allowed from domain(and its subdomains)
	// - executable scripts is only allowed from self(& subdomains).
	// - DOM xss(eg setting innerHtml) is blocked by require-trusted-types.
	//
	// https://developer.mozilla.org/en-US/docs/Web/HTTP/CSP
	return fmt.Sprintf(
		"default-src 'self' %s *.%s; img-src 'self' *; media-src 'self' %s *.%s; object-src 'none'; base-uri 'none'; require-trusted-types-for 'script'; script-src 'self' %s *.%s 'unsafe-inline' 'nonce-%s';",
		domain, domain,
		domain, domain,
		domain, domain, nonce,
	)
}

// ratelimit middleware.
const (
	// DefaultRateLimit is the maximum requests allowed (from one IP address) per second, by default.
	//
	// The figure chosen here is because;
	// [github] uses a rate limit of 1 reqs/sec (5_000 reqs/hr).
	// [twitter] uses 1 reqs/sec (900 reqs/15mins).
	// [stripe] uses 100 reqs/sec.
	//
	// [github]: https://docs.github.com/en/developers/apps/building-github-apps/rate-limits-for-github-apps
	// [twitter]: https://developer.twitter.com/en/docs/twitter-api/rate-limits
	// [stripe]: https://stripe.com/docs/rate-limits
	DefaultRateLimit = 100.00
)

// loadshed middleware.
const (
	// DefaultLoadShedSamplingPeriod is the duration over which we calculate response latencies by default.
	DefaultLoadShedSamplingPeriod = 12 * time.Minute
	// DefaultLoadShedMinSampleSize is the minimum number of past requests that have to be available, in the last `loadShedSamplingPeriod` for us to make a decision, by default.
	// If there were fewer requests(than `loadShedMinSampleSize`) in the `loadShedSamplingPeriod`, then we do decide to let things continue without load shedding.
	DefaultLoadShedMinSampleSize = 50
	// DefaultLoadShedBreachLatency is the latency at which point we start dropping requests, by default.
	//
	// The value chosen here is because;
	// The wikipedia [monitoring] dashboards are public.
	// In there we can see that the p95 [response] times for http GET requests is ~700ms, & the p95 response times for http POST requests is ~900ms.
	// Thus, we'll use a `loadShedBreachLatency` of ~700ms. We hope we can do better than wikipedia(chuckle emoji.)
	//
	// [monitoring]: https://grafana.wikimedia.org/?orgId=1
	// [response]: https://grafana.wikimedia.org/d/RIA1lzDZk/application-servers-red?orgId=1
	DefaultLoadShedBreachLatency = 700 * time.Millisecond
	// DefaultLoadShedPercentile is percentile used to check for load breach, by default.
	DefaultLoadShedPercentile = 75
)

// cors middleware.
const (
	// DefaultCorsCacheDuration is the length in time that preflight responses will be cached by default.
	// 2hrs is chosen since that is the maximum for chromium based browsers.
	// Firefox had a maximum of 24hrs as at the time of writing.
	DefaultCorsCacheDuration = 2 * time.Hour
)

// session middleware.
const (
	// DefaultSessionCookieDuration is the duration that session cookie will be valid for by default.
	// [django] uses a value of 2 weeks by default.
	//
	// [django]: https://docs.djangoproject.com/en/4.1/ref/settings/#session-cookie-age
	DefaultSessionCookieDuration = 14 * time.Hour
)

// DefaultSessionAntiReplayFunc is the function used, by default, to try and mitigate against [replay attacks].
// It is a no-op.
//
// [replay attacks]: https://en.wikipedia.org/wiki/Replay_attack
func DefaultSessionAntiReplayFunc(r http.Request) string { return "" }

// ClientIpStrategy is a middleware option that describes the strategy to use when fetching the client's IP address.
//
// Warning: This should be used with caution. Clients CAN easily spoof IP addresses.
// Fetching the "real" client is done in a best-effort basis and can be [grossly inaccurate & precarious].
// You should especially heed this warning if you intend to use the IP addresses for security related activities.
// Proceed at your own risk.
//
// [grossly inaccurate & precarious]: https://adam-p.ca/blog/2022/03/x-forwarded-for/
type ClientIpStrategy = clientip.ClientIpStrategy

// clientip middleware.
const (
	// DirectIpStrategy derives the client IP from [http.Request.RemoteAddr].
	// It should be used if the server accepts direct connections, rather than through a proxy.
	DirectIpStrategy = clientip.DirectIpStrategy

	// LeftIpStrategy derives the client IP from the leftmost valid & non-private IP address in the `X-Fowarded-For` or `Forwarded` header.
	LeftIpStrategy = clientip.LeftIpStrategy

	// RightIpStrategy derives the client IP from the rightmost valid & non-private IP address in the `X-Fowarded-For` or `Forwarded` header.
	RightIpStrategy = clientip.RightIpStrategy

	// ProxyIpStrategy derives the client IP from the [PROXY protocol v1].
	// This should be used when your application is behind a TCP proxy that uses the v1 PROXY protocol.
	//
	// [PROXY protocol v1]: https://www.haproxy.org/download/2.8/doc/proxy-protocol.txt
	ProxyIpStrategy = clientip.ProxyIpStrategy
)

// SingleIpStrategy derives the client IP from http header headerName.
//
// headerName MUST NOT be either `X-Forwarded-For` or `Forwarded`.
// It can be something like `CF-Connecting-IP`, `Fastly-Client-IP`, `Fly-Client-IP`, etc; depending on your usecase.
func SingleIpStrategy(headerName string) ClientIpStrategy {
	return clientip.SingleIpStrategy(headerName)
}

const (
	// DefaultMaxBodyBytes is the value used as the limit for incoming request bodies, if a custom value was not provided.
	//
	// [Nginx] uses a default value of 1MB, [Apache] uses default of 1GB whereas [Haproxy] does not have such a limit.
	//
	// The max size for http [forms] in Go is 10MB. The max size of the entire bible in text form is ~5MB.
	// Thus here, we are going to use the 2 times the default size for forms.
	// Note that; from the [code] and [docs], it looks like; if you set the maxBodyBytes, this also becomes the maxFormSize.
	//
	// [Nginx]: http://nginx.org/en/docs/http/ngx_http_core_module.html#client_max_body_size
	// [Apache]: https://httpd.apache.org/docs/2.4/mod/core.html#limitrequestbody
	// [Haproxy]: https://discourse.haproxy.org/t/how-can-you-configure-the-nginx-client-max-body-size-equivalent-in-haproxy/1690/2
	// [forms]: https://github.com/golang/go/blob/go1.20.3/src/net/http/request.go#L1233-L1235
	// [code]: https://github.com/golang/go/blob/go1.20.3/src/net/http/request.go#L1233-L1235
	// [code]: https://pkg.go.dev/net/http#Request.ParseForm
	DefaultMaxBodyBytes = uint64(2 * 10 * 1024 * 1024) // 20MB

	// DefaultServerLogLevel is the log level of the logger that will be passed into [http.Server.ErrorLog], if no custom value is provided.
	DefaultServerLogLevel = slog.LevelInfo

	// DefaultDrainDuration is the duration to wait for between receiving a shutdown signal and starting to shutdown the server, if a custom one is not provided.
	DefaultDrainDuration = 13 * time.Second

	// LetsEncryptProductionUrl is the URL of [letsencrypt's] certificate authority directory endpoint for production.
	LetsEncryptProductionUrl = "https://acme-v02.api.letsencrypt.org/directory"
	// LetsEncryptStagingUrl is the URL of [letsencrypt's] certificate authority directory endpoint for staging.
	LetsEncryptStagingUrl = "https://acme-staging-v02.api.letsencrypt.org/directory"
)

const (
	defaultReadHeaderTimeout = 1 * time.Second
	defaultReadTimeout       = defaultReadHeaderTimeout + (1 * time.Second)
	defaultWriteTimeout      = defaultReadTimeout + (1 * time.Second)
	defaultHandlerTimeout    = defaultWriteTimeout + (10 * time.Second)
	// defaultShutdownTimeout is the default maximum duration to wait for in-flight requests to complete, once drainDuration has elapsed.
	defaultShutdownTimeout = defaultHandlerTimeout + (1 * time.Second)
	defaultIdleTimeout     = defaultHandlerTimeout + (100 * time.Second)
)

// Opts are the various parameters(optionals) that can be used to configure ong.
//
// Use either [New], [WithOpts], [DevOpts], [CertOpts], [AcmeOpts] or [LetsEncryptOpts] to get a valid Opts.
type Opts struct {
	// middlewareOpts are parameters that are used by middleware.
	middlewareOpts
	// serverOpts are parameters that are used by server.
	serverOpts
}

// String implements [fmt.Stringer]
func (o Opts) String() string {
	return fmt.Sprintf(`Opts{
  middlewareOpts: %v
  serverOpts: %v
}`,
		o.middlewareOpts,
		o.serverOpts,
	)
}

// GoString implements [fmt.GoStringer]
func (o Opts) GoString() string {
	return o.String()
}

// New returns a new Opts.
// It panics on error.
//
// domain is the domain name of your website. It can be an exact domain, subdomain or wildcard.
// httpsPort is the TLS port where the server will listen on. Http requests will also redirected to that port.
//
// logger is an [slog.Logger] that will be used for logging. It is used in the server, it's use in middlewares is only if [logFunc] is nil.
//
// secretKey is used for securing signed data. It should be unique & kept secret.
// If it becomes compromised, generate a new one and restart your application using the new one.
//
// clientIpStrategy is the algorithm to use when fetching the client's IP address; see [ClientIpStrategy].
// It is important to choose your strategy carefully, see the warning in [ClientIpStrategy].
//
// logFunc is a function that dictates what/how middleware is going to log. It is also used to log any recovered panics in the middleware.
// This function is not used in the server.
// If it is nil, a suitable default(that utilizes [logger]) is used. To disable logging, use a function that does nothing.
//
// rateLimit is the maximum requests allowed (from one IP address) per second. If it is less than 1.0, [DefaultRateLimit] is used instead.
// Up to rateLimit(rounded up) requests are allowed at the same instant.
// For IPv6, the limit applies to the /64 prefix. The /56 and /48 prefixes have a limit that is 8 and 64 times higher respectively.
//
// loadShedSamplingPeriod is the duration over which we calculate response latencies for purposes of determining whether to loadshed. If it is less than 1second, [DefaultLoadShedSamplingPeriod] is used instead.
// loadShedMinSampleSize is the minimum number of past requests that have to be available, in the last [loadShedSamplingPeriod] for us to make a decision, by default.
// If there were fewer requests(than [loadShedMinSampleSize]) in the [loadShedSamplingPeriod], then we do decide to let things continue without load shedding.
// If it is less than 1, [DefaultLoadShedMinSampleSize] is used instead.
// loadShedBreachLatency is the latency at which point we start dropping(loadshedding) requests. If it is less than 1nanosecond, [DefaultLoadShedBreachLatency] is used instead.
// loadShedPercentile is percentile used to check for load breach, by default. It should be in the range 0 to 100(inclusive).
//
// cspPolicy returns the Content-Security-Policy value for each request. It receives the configured domain and the request nonce.
// If it is nil, [DefaultCSPPolicy] is used instead. It must be safe for concurrent use.
//
// allowedOrigins, allowedMethods, allowedHeaders, allowCredentials & corsCacheDuration are used by the CORS middleware.
// If allowedOrigins is nil, [domain] and its www variant are used. Use []string{"*"} to allow all.
// The wildcard "*" can only be used on its own. Wildcard subdomains like `https://*.example.com` are not supported.
// If allowedMethods is nil, "GET", "POST", "HEAD" are allowed. Use []string{"*"} to allow all.
// If allowedHeaders is nil, "Origin", "Accept", "Content-Type", "X-Requested-With" are allowed. Use []string{"*"} to allow all.
// allowCredentials indicates whether the request can include user credentials like cookies, HTTP authentication or client side SSL certificates.
// corsCacheDuration is the duration that preflight responses will be cached. If it is less than 1second, [DefaultCorsCacheDuration] is used instead, 0 second is an exception and is used as is.
//
// trustedCsrfOrigins is a list of origins that the CSRF middleware trusts. If it is nil, no extra origins are trusted.
//
// sessionCookieDuration is the duration that session cookie will be valid. If it is less than 1second, [DefaultSessionCookieDuration] is used instead.
// sessionAntiReplayFunc is the function used to return a token that will be used to try and mitigate against [replay attacks]. This mitigation not foolproof.
// If it is nil, [DefaultSessionAntiReplayFunc] is used instead.
//
// maxBodyBytes is the maximum size in bytes for incoming request bodies. If this is zero, a reasonable default is used.
//
// serverLogLevel is the log level of the logger that will be passed into [http.Server.ErrorLog]
//
// readHeaderTimeout is the amount of time a server will be allowed to read request headers.
// readTimeout is the maximum duration a server will use for reading the entire request, including the body.
// writeTimeout is the maximum duration before a server times out writes of the response.
// idleTimeout is the maximum amount of time to wait for the next request when keep-alives are enabled.
// drainDuration is the duration to wait for after receiving a shutdown signal and actually starting to shutdown the server.
// This is important especially in applications running in places like kubernetes.
// The server continues to accept requests during this duration.
// shutdownTimeout is the maximum duration to wait for in-flight requests to complete, once drainDuration has elapsed.
// Requests that are still in-flight after that are cut off. It should be greater than writeTimeout and the duration of the slowest handler.
//
// certFile is a path to a tls certificate.
// keyFile is a path to a tls key.
//
// acmeEmail is the e-address that will be used if/when procuring certificates from an [ACME] certificate authority, eg [letsencrypt].
// tlsHosts is the list of hosts for which we are allowed to fetch TLS certificates for. Wildcards are also accepted.
// If tlsHosts is nil, [domain] is used instead.
// acmeDirectoryUrl is the URL of the [ACME] certificate authority's directory endpoint.
//
// If certFile is a non-empty string, this will enable tls using certificates found on disk.
// If acmeEmail is a non-empty string, this will enable tls using certificates procured from an [ACME] certificate authority.
//
// clientCertificatePool is an [x509.CertPool], that will be used to verify client certificates.
// Use this option if you would like to perform mutual TLS authentication.
// The given pool will be used as is, without modification.
//
// [replay attacks]: https://en.wikipedia.org/wiki/Replay_attack
// [ACME]: https://en.wikipedia.org/wiki/Automatic_Certificate_Management_Environment
// [letsencrypt]: https://letsencrypt.org/
func New(
	// common
	domain string,
	httpsPort uint16,
	logger *slog.Logger,

	// middleware
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logFunc func(r http.Request, response http.Header, statusCode int, fields []any),
	rateLimit float64,
	loadShedSamplingPeriod time.Duration,
	loadShedMinSampleSize int,
	loadShedBreachLatency time.Duration,
	loadShedPercentile float64,
	cspPolicy CSPPolicyFunc,
	allowedOrigins []string,
	allowedMethods []string,
	allowedHeaders []string,
	allowCredentials bool,
	corsCacheDuration time.Duration,
	trustedCsrfOrigins []string,
	sessionCookieDuration time.Duration,
	sessionAntiReplayFunc func(r http.Request) string,
	// server
	maxBodyBytes uint64,
	serverLogLevel slog.Level,
	readHeaderTimeout time.Duration,
	readTimeout time.Duration,
	writeTimeout time.Duration,
	idleTimeout time.Duration,
	drainDuration time.Duration,
	shutdownTimeout time.Duration,
	certFile string,
	keyFile string,
	acmeEmail string,
	tlsHosts []string,
	acmeDirectoryUrl string,
	clientCertificatePool *x509.CertPool,
) Opts {
	middlewareOpts, err := newMiddlewareOpts(
		domain,
		httpsPort,
		logger,
		secretKey,
		clientIpStrategy,
		logFunc,
		rateLimit,
		loadShedSamplingPeriod,
		loadShedMinSampleSize,
		loadShedBreachLatency,
		loadShedPercentile,
		cspPolicy,
		allowedOrigins,
		allowedMethods,
		allowedHeaders,
		allowCredentials,
		corsCacheDuration,
		trustedCsrfOrigins,
		sessionCookieDuration,
		sessionAntiReplayFunc,
	)
	if err != nil {
		panic(err)
	}

	return Opts{
		middlewareOpts: middlewareOpts,
		serverOpts: newServerOpts(
			domain,
			httpsPort,
			maxBodyBytes,
			serverLogLevel,
			readHeaderTimeout,
			readTimeout,
			writeTimeout,
			idleTimeout,
			drainDuration,
			shutdownTimeout,
			certFile,
			keyFile,
			acmeEmail,
			tlsHosts,
			acmeDirectoryUrl,
			clientCertificatePool,
		),
	}
}

// WithOpts returns a new Opts that has sensible defaults.
// It panics on error.
//
// See [New] for extra documentation.
func WithOpts(
	// middleware
	domain string,
	httpsPort uint16,
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logger *slog.Logger,
	// server
) Opts {
	certFile, keyFile := createDevCertKey(logger)

	return New(
		// common
		domain,
		httpsPort,
		logger,

		// middleware
		secretKey,
		clientIpStrategy,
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
		// server
		DefaultMaxBodyBytes,
		DefaultServerLogLevel,
		defaultReadHeaderTimeout,
		defaultReadTimeout,
		defaultWriteTimeout,
		defaultIdleTimeout,
		DefaultDrainDuration,
		defaultShutdownTimeout,
		certFile,
		keyFile,
		"",
		nil,
		"",
		nil,
	)
}

// WithCSPPolicy returns a copy of o that uses policy for Content-Security-Policy values.
// If policy is nil, [DefaultCSPPolicy] is used instead.
func (o Opts) WithCSPPolicy(policy CSPPolicyFunc) Opts {
	if policy == nil {
		policy = DefaultCSPPolicy
	}
	o.CSPPolicy = policy
	return o
}

// DevOpts returns a new Opts that has sensible defaults, especially for dev environments.
// It also automatically creates & configures the developer TLS certificates/key.
// It panics on error.
//
// See [New] for extra documentation.
func DevOpts(logger *slog.Logger, secretKey string) Opts {
	domain := "localhost"
	httpsPort := uint16(65081)
	certFile, keyFile := createDevCertKey(logger)

	return New(
		// common
		domain,
		httpsPort,
		logger,

		// middleware
		secretKey,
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
		// server
		DefaultMaxBodyBytes,
		DefaultServerLogLevel,
		defaultReadHeaderTimeout,
		defaultReadTimeout,
		defaultWriteTimeout,
		defaultIdleTimeout,
		DefaultDrainDuration,
		defaultShutdownTimeout,
		certFile,
		keyFile,
		"",
		nil,
		"",
		nil,
	)
}

// CertOpts returns a new Opts that has sensible defaults given certFile & keyFile.
// It panics on error.
//
// See [New] for extra documentation.
func CertOpts(
	// middleware
	domain string,
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logger *slog.Logger,
	// server
	certFile string,
	keyFile string,
	tlsHosts []string,
) Opts {
	httpsPort := uint16(443)

	return New(
		// common
		domain,
		httpsPort,
		logger,

		// middleware
		secretKey,
		clientIpStrategy,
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
		// server
		DefaultMaxBodyBytes,
		DefaultServerLogLevel,
		defaultReadHeaderTimeout,
		defaultReadTimeout,
		defaultWriteTimeout,
		defaultIdleTimeout,
		DefaultDrainDuration,
		defaultShutdownTimeout,
		certFile,
		keyFile,
		"",
		tlsHosts,
		"",
		nil,
	)
}

// AcmeOpts returns a new Opts that procures certificates from an [ACME] certificate authority.
// It panics on error.
// Also see [LetsEncryptOpts]
//
// See [New] for extra documentation.
//
// [ACME]: https://en.wikipedia.org/wiki/Automatic_Certificate_Management_Environment
func AcmeOpts(
	// middleware
	domain string,
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logger *slog.Logger,
	// server
	acmeEmail string,
	tlsHosts []string,
	acmeDirectoryUrl string,
) Opts {
	httpsPort := uint16(443)

	return New(
		// common
		domain,
		httpsPort,
		logger,

		// middleware
		secretKey,
		clientIpStrategy,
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
		// server
		DefaultMaxBodyBytes,
		DefaultServerLogLevel,
		defaultReadHeaderTimeout,
		defaultReadTimeout,
		defaultWriteTimeout,
		defaultIdleTimeout,
		DefaultDrainDuration,
		defaultShutdownTimeout,
		"",
		"",
		acmeEmail,
		tlsHosts,
		acmeDirectoryUrl,
		nil,
	)
}

// LetsEncryptOpts returns a new Opts that procures certificates from [letsencrypt].
// It panics on error.
// Also see [AcmeOpts]
//
// See [New] for extra documentation.
//
// [letsencrypt]: https://letsencrypt.org/
func LetsEncryptOpts(
	// middleware
	domain string,
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logger *slog.Logger,
	// server
	acmeEmail string,
	tlsHosts []string,
) Opts {
	httpsPort := uint16(443)

	return New(
		// common
		domain,
		httpsPort,
		logger,

		// middleware
		secretKey,
		clientIpStrategy,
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
		// server
		DefaultMaxBodyBytes,
		DefaultServerLogLevel,
		defaultReadHeaderTimeout,
		defaultReadTimeout,
		defaultWriteTimeout,
		defaultIdleTimeout,
		DefaultDrainDuration,
		defaultShutdownTimeout,
		"",
		"",
		acmeEmail,
		tlsHosts,
		"",
		nil,
	)
}

// secureKey is a custom string that does not reveal its content when printed.
type secureKey string

// String implements [fmt.Stringer]
func (s secureKey) String() string {
	if len(s) <= 0 {
		return "secureKey(<EMPTY>)"
	}
	return fmt.Sprintf("secureKey(%s<REDACTED>)", string(s[0]))
}

// GoString implements [fmt.GoStringer]
func (s secureKey) GoString() string {
	return s.String()
}

// middlewareOpts are parameters that are used by middleware.
type middlewareOpts struct {
	Domain    string
	HttpsPort uint16
	Logger    *slog.Logger

	// When printing a struct, fmt does not invoke custom formatting methods on unexported fields.
	// We thus need to make this field to be exported.
	// - https://pkg.go.dev/fmt#:~:text=When%20printing%20a%20struct
	// - https://go.dev/play/p/wL2gqumZ23b
	SecretKey        secureKey
	ClientIpStrategy ClientIpStrategy
	LogFunc          func(r http.Request, response http.Header, statusCode int, fields []any)

	// ratelimit
	RateLimit float64

	// loadshed
	LoadShedSamplingPeriod time.Duration
	LoadShedMinSampleSize  int
	LoadShedBreachLatency  time.Duration
	LoadShedPercentile     float64

	// CSPPolicy returns the Content-Security-Policy value for each request.
	CSPPolicy CSPPolicyFunc

	// cors
	AllowedOrigins    []string
	AllowedMethods    []string
	AllowedHeaders    []string
	AllowCredentials  bool
	CorsCacheDuration time.Duration

	// csrf
	TrustedCsrfOrigins []string

	// session
	SessionCookieDuration time.Duration
	SessionAntiReplayFunc func(r http.Request) string // Does NOT take a pointer to http.Request for security reasons.
}

// String implements [fmt.Stringer]
func (m middlewareOpts) String() string {
	return fmt.Sprintf(`middlewareOpts{
  Domain: %s,
  HttpsPort: %d,
  SecretKey: %s,
  ClientIpStrategy: %v,
  RateLimit: %v,
  LoadShedSamplingPeriod: %v,
  LoadShedMinSampleSize: %v,
  LoadShedBreachLatency: %v,
  LoadShedPercentile: %v,
  CSPPolicy: %T,
  AllowedOrigins: %v,
  AllowedMethods: %v,
  AllowedHeaders: %v,
  AllowCredentials: %v,
  CorsCacheDuration: %v,
  TrustedCsrfOrigins: %v,
  SessionCookieDuration: %v,
  SessionAntiReplayFunc: %T,
}`,
		m.Domain,
		m.HttpsPort,
		m.SecretKey,
		m.ClientIpStrategy,
		m.RateLimit,
		m.LoadShedSamplingPeriod,
		m.LoadShedMinSampleSize,
		m.LoadShedBreachLatency,
		m.LoadShedPercentile,
		m.CSPPolicy,
		m.AllowedOrigins,
		m.AllowedMethods,
		m.AllowedHeaders,
		m.AllowCredentials,
		m.CorsCacheDuration,
		m.TrustedCsrfOrigins,
		m.SessionCookieDuration,
		m.SessionAntiReplayFunc,
	)
}

// GoString implements [fmt.GoStringer]
func (m middlewareOpts) GoString() string {
	return m.String()
}

func newMiddlewareOpts(
	domain string,
	httpsPort uint16,
	logger *slog.Logger,
	secretKey string,
	clientIpStrategy ClientIpStrategy,
	logFunc func(r http.Request, response http.Header, statusCode int, fields []any),
	rateLimit float64,
	loadShedSamplingPeriod time.Duration,
	loadShedMinSampleSize int,
	loadShedBreachLatency time.Duration,
	loadShedPercentile float64,
	cspPolicy CSPPolicyFunc,
	allowedOrigins []string,
	allowedMethods []string,
	allowedHeaders []string,
	allowCredentials bool,
	corsCacheDuration time.Duration,
	trustedCsrfOrigins []string,
	sessionCookieDuration time.Duration,
	sessionAntiReplayFunc func(r http.Request) string,
) (middlewareOpts, error) {
	if err := acme.Validate(domain); err != nil {
		return middlewareOpts{}, err
	}

	if strings.Contains(domain, "*") {
		// remove the `*` and `.`
		domain = domain[2:]
	}

	if logger == nil && logFunc == nil {
		return middlewareOpts{}, errors.New("both logger and logFunc should not be nil at the same time")
	}

	if err := cry.IsSecure(secretKey); err != nil {
		return middlewareOpts{}, err
	}

	if err := validateLoadShedPercentile(loadShedPercentile); err != nil {
		return middlewareOpts{}, err
	}

	if cspPolicy == nil {
		cspPolicy = DefaultCSPPolicy
	}

	{ // cors validation.
		if err := validateAllowedOrigins(allowedOrigins); err != nil {
			return middlewareOpts{}, err
		}
		if err := validateAllowedMethods(allowedMethods); err != nil {
			return middlewareOpts{}, err
		}
		if err := validateAllowedHeaders(allowedHeaders); err != nil {
			return middlewareOpts{}, err
		}
		if err := validateAllowCredentials(allowCredentials, allowedOrigins, allowedMethods, allowedHeaders); err != nil {
			return middlewareOpts{}, err
		}

		if corsCacheDuration < 1*time.Second && (corsCacheDuration != 0*time.Second) {
			// It is measured in seconds.
			// Specifying a value of 0 tells browsers not to cache the preflight response, hence we should make it possible for one to specify zero seconds.
			corsCacheDuration = DefaultCorsCacheDuration
		}
	}

	if err := validateTrustedCsrfOrigins(trustedCsrfOrigins); err != nil {
		return middlewareOpts{}, err
	}

	return middlewareOpts{
		Domain:           domain,
		HttpsPort:        httpsPort,
		Logger:           logger,
		SecretKey:        secureKey(secretKey),
		ClientIpStrategy: clientIpStrategy,
		LogFunc:          logFunc,

		// ratelimiter
		RateLimit: rateLimit,

		// loadshed
		LoadShedSamplingPeriod: loadShedSamplingPeriod,
		LoadShedMinSampleSize:  loadShedMinSampleSize,
		LoadShedBreachLatency:  loadShedBreachLatency,
		LoadShedPercentile:     loadShedPercentile,

		// csp
		CSPPolicy: cspPolicy,

		// cors
		AllowedOrigins:    allowedOrigins,
		AllowedMethods:    allowedMethods,
		AllowedHeaders:    allowedHeaders,
		AllowCredentials:  allowCredentials,
		CorsCacheDuration: corsCacheDuration,

		// csrf
		TrustedCsrfOrigins: trustedCsrfOrigins,

		// session
		SessionCookieDuration: sessionCookieDuration,
		SessionAntiReplayFunc: sessionAntiReplayFunc,
	}, nil
}

type tlsOpts struct {
	// if certFile is present, tls will be served from certificates on disk.
	CertFile string
	KeyFile  string
	// if acmeEmail is present, tls will be served from ACME certificates.
	AcmeEmail string
	// TlsHosts can contain a wildcard.
	// However, the certificate issued will NOT be wildcard certs; since letsencrypt only issues wildcard certs via DNS-01 challenge
	// Instead, we'll get a certificate per subdomain.
	// see; https://letsencrypt.org/docs/faq/#does-let-s-encrypt-issue-wildcard-certificates
	TlsHosts []string
	// URL of the ACME certificate authority's directory endpoint.
	AcmeDirectoryUrl      string
	ClientCertificatePool *x509.CertPool
}

// String implements [fmt.Stringer]
func (t tlsOpts) String() string {
	return fmt.Sprintf(`tlsOpts{
  CertFile: %v,
  KeyFile: %v,
  AcmeEmail: %v,
  TlsHosts: %v,
  AcmeDirectoryUrl: %v,
  ClientCertificatePool: %v,
}`,
		t.CertFile,
		t.KeyFile,
		t.AcmeEmail,
		t.TlsHosts,
		t.AcmeDirectoryUrl,
		t.ClientCertificatePool,
	)
}

// GoString implements [fmt.GoStringer]
func (t tlsOpts) GoString() string {
	return t.String()
}

// serverOpts are the various parameters(optionals) that can be used to configure a HTTP server.
type serverOpts struct {
	httpsPort         uint16 // tcp port is a 16bit unsigned integer.
	MaxBodyBytes      uint64 // max size of request body allowed.
	ServerLogLevel    slog.Level
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	DrainDuration     time.Duration
	ShutdownTimeout   time.Duration

	Tls tlsOpts

	// the following ones are created automatically
	Host          string
	ServerPort    string
	ServerAddress string
	Network       string
	HttpPort      string
}

func newServerOpts(
	domain string,
	httpsPort uint16,
	maxBodyBytes uint64,
	serverLogLevel slog.Level,
	readHeaderTimeout time.Duration,
	readTimeout time.Duration,
	writeTimeout time.Duration,
	idleTimeout time.Duration,
	drainDuration time.Duration,
	shutdownTimeout time.Duration,
	certFile string,
	keyFile string,
	acmeEmail string, // if present, tls will be served from acme certificates.
	tlsHosts []string,
	acmeDirectoryUrl string,
	clientCertificatePool *x509.CertPool,
) serverOpts {
	serverPort := fmt.Sprintf(":%d", httpsPort)
	host := "127.0.0.1"
	if httpsPort == 80 || httpsPort == 443 {
		// bind to both tcp4 and tcp6
		// https://github.com/golang/go/issues/48723
		host = "0.0.0.0"
	}
	serverAddress := fmt.Sprintf("%s%s", host, serverPort)

	httpPort := uint16(80)
	if httpsPort != 443 {
		httpPort = httpsPort - 1
	}

	if maxBodyBytes <= 0 {
		maxBodyBytes = DefaultMaxBodyBytes
	}

	if acmeEmail != "" && acmeDirectoryUrl == "" {
		acmeDirectoryUrl = LetsEncryptProductionUrl
		if os.Getenv("ONG_RUNNING_IN_TESTS") != "" {
			acmeDirectoryUrl = LetsEncryptStagingUrl
		}
	}

	if len(tlsHosts) < 1 {
		tlsHosts = []string{domain}
	}

	return serverOpts{
		httpsPort:         httpsPort,
		MaxBodyBytes:      maxBodyBytes,
		ServerLogLevel:    serverLogLevel,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		DrainDuration:     drainDuration,
		ShutdownTimeout:   shutdownTimeout,

		Tls: tlsOpts{
			CertFile:              certFile,
			KeyFile:               keyFile,
			AcmeEmail:             acmeEmail,
			TlsHosts:              tlsHosts,
			AcmeDirectoryUrl:      acmeDirectoryUrl,
			ClientCertificatePool: clientCertificatePool,
		},

		// this ones are created automatically
		Host:          host,
		ServerPort:    serverPort,
		ServerAddress: serverAddress,
		Network:       "tcp",
		HttpPort:      fmt.Sprintf(":%d", httpPort),
	}
}

// String implements [fmt.Stringer]
func (s serverOpts) String() string {
	return fmt.Sprintf(`serverOpts{
  httpsPort: %v,
  MaxBodyBytes: %v,
  ServerLogLevel: %v,
  ReadHeaderTimeout: %v,
  ReadTimeout: %v,
  WriteTimeout: %v,
  IdleTimeout: %v,
  DrainDuration: %v,
  ShutdownTimeout: %v,
  Tls: %v,
  Host: %v,
  ServerPort: %v,
  ServerAddress: %v,
  Network: %v,
  HttpPort: %v,
}`,
		s.httpsPort,
		s.MaxBodyBytes,
		s.ServerLogLevel,
		s.ReadHeaderTimeout,
		s.ReadTimeout,
		s.WriteTimeout,
		s.IdleTimeout,
		s.DrainDuration,
		s.ShutdownTimeout,
		s.Tls,
		s.Host,
		s.ServerPort,
		s.ServerAddress,
		s.Network,
		s.HttpPort,
	)
}

// GoString implements [fmt.GoStringer]
func (s serverOpts) GoString() string {
	return s.String()
}

// Equal compares two Opts for equality.
// It was added for testing purposes.
func (o Opts) Equal(other Opts) bool {
	{
		if o.serverOpts.httpsPort != other.serverOpts.httpsPort {
			return false
		}
		if o.serverOpts.MaxBodyBytes != other.serverOpts.MaxBodyBytes {
			return false
		}
		if o.serverOpts.ServerLogLevel != other.serverOpts.ServerLogLevel {
			return false
		}
		if o.serverOpts.ReadHeaderTimeout != other.serverOpts.ReadHeaderTimeout {
			return false
		}
		if o.serverOpts.ReadTimeout != other.serverOpts.ReadTimeout {
			return false
		}
		if o.serverOpts.WriteTimeout != other.serverOpts.WriteTimeout {
			return false
		}
		if o.serverOpts.IdleTimeout != other.serverOpts.IdleTimeout {
			return false
		}
		if o.serverOpts.DrainDuration != other.serverOpts.DrainDuration {
			return false
		}
		if o.serverOpts.ShutdownTimeout != other.serverOpts.ShutdownTimeout {
			return false
		}
		if o.serverOpts.Host != other.serverOpts.Host {
			return false
		}
		if o.serverOpts.ServerPort != other.serverOpts.ServerPort {
			return false
		}
		if o.serverOpts.ServerAddress != other.serverOpts.ServerAddress {
			return false
		}
		if o.serverOpts.Network != other.serverOpts.Network {
			return false
		}
		if o.serverOpts.HttpPort != other.serverOpts.HttpPort {
			return false
		}

		if o.serverOpts.Tls.CertFile != other.serverOpts.Tls.CertFile {
			return false
		}
		if o.serverOpts.Tls.KeyFile != other.serverOpts.Tls.KeyFile {
			return false
		}
		if o.serverOpts.Tls.AcmeEmail != other.serverOpts.Tls.AcmeEmail {
			return false
		}
		if !slices.Equal(o.serverOpts.Tls.TlsHosts, other.serverOpts.Tls.TlsHosts) {
			return false
		}
		if o.serverOpts.Tls.AcmeDirectoryUrl != other.serverOpts.Tls.AcmeDirectoryUrl {
			return false
		}
		if o.serverOpts.Tls.ClientCertificatePool != other.serverOpts.Tls.ClientCertificatePool {
			return false
		}
	}

	{
		if o.Domain != other.Domain {
			return false
		}
		if o.HttpsPort != other.HttpsPort {
			return false
		}
		if o.SecretKey != other.SecretKey {
			return false
		}
		if o.ClientIpStrategy != other.ClientIpStrategy {
			return false
		}

		if int(o.RateLimit) != int(other.RateLimit) {
			return false
		}

		if o.LoadShedSamplingPeriod != other.LoadShedSamplingPeriod {
			return false
		}
		if o.LoadShedMinSampleSize != other.LoadShedMinSampleSize {
			return false
		}
		if o.LoadShedBreachLatency != other.LoadShedBreachLatency {
			return false
		}
		if int64(o.LoadShedPercentile) != int64(other.LoadShedPercentile) {
			return false
		}

		if (o.CSPPolicy == nil) != (other.CSPPolicy == nil) {
			return false
		}
		if o.CSPPolicy != nil && o.CSPPolicy(o.Domain, "nonce") != other.CSPPolicy(other.Domain, "nonce") {
			return false
		}

		{
			if !slices.Equal(o.middlewareOpts.AllowedOrigins, other.middlewareOpts.AllowedOrigins) {
				return false
			}
			if !slices.Equal(o.middlewareOpts.AllowedMethods, other.middlewareOpts.AllowedMethods) {
				return false
			}
			if !slices.Equal(o.middlewareOpts.AllowedHeaders, other.middlewareOpts.AllowedHeaders) {
				return false
			}
			if o.middlewareOpts.AllowCredentials != other.middlewareOpts.AllowCredentials {
				return false
			}
			if o.CorsCacheDuration != other.CorsCacheDuration {
				return false
			}
		}

		if !slices.Equal(o.TrustedCsrfOrigins, other.TrustedCsrfOrigins) {
			return false
		}

		if o.SessionCookieDuration != other.SessionCookieDuration {
			return false
		}
		if o.SessionAntiReplayFunc(http.Request{}) != other.SessionAntiReplayFunc(http.Request{}) {
			return false
		}
	}
	return true
}
