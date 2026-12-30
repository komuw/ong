package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/komuw/ong/config"
	"github.com/komuw/ong/internal/tst"
	"github.com/komuw/ong/log"
	"github.com/komuw/ong/middleware"
	"github.com/komuw/ong/mux"

	"go.akshayshah.org/attest"
	"golang.org/x/sys/unix"
)

// todo: enable this.
//
// This is disabled because `server.Run()` starts a http server(aka goroutine)
// which is still running at the end of the test. Thus is technically a leak.
//
// func TestMain(m *testing.M) {
// 	// call flag.Parse() here if TestMain uses flags
// 	goleak.VerifyTestMain(m)
// }

const tlsFingerPrintKey = "TlsFingerPrintKey"

func someServerTestHandler(msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(tlsFingerPrintKey, middleware.ClientFingerPrint(r))

		if _, err := io.ReadAll(r.Body); err != nil {
			// This is where the error produced by `http.MaxBytesHandler` is produced at.
			// ie, its produced when a read is made.
			fmt.Fprint(w, err.Error())
			return
		}

		fmt.Fprint(w, msg)
	}
}

func TestServer(t *testing.T) {
	t.Parallel()

	tr := &http.Transport{
		// since we are using self-signed certificates, we need to skip verification.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	client := &http.Client{Transport: tr}
	t.Cleanup(func() {
		// Without this, `uber/goleak` would report a leak.
		// see: https://github.com/uber-go/goleak/issues/87
		client.CloseIdleConnections()
	})

	l := log.New(context.Background(), &bytes.Buffer{}, 500)

	t.Run("tls", func(t *testing.T) {
		t.Parallel()

		port := tst.GetPort()
		uri := "/api"
		msg := "hello world"
		mx := mux.New(
			config.WithOpts("localhost", port, tst.SecretKey(), config.DirectIpStrategy, l),
			nil,
			mux.NewRoute(
				uri,
				mux.MethodGet,
				someServerTestHandler(msg),
			),
		)

		go func() {
			err := Run(
				mx,
				config.WithOpts(
					"localhost",
					port,
					tst.SecretKey(),
					config.DirectIpStrategy,
					l,
				),
			)
			attest.Ok(t, err)
		}()

		// await for the server to start.
		attest.Ok(t, tst.Ping(port))

		{ // https server.
			res, err := client.Get(fmt.Sprintf(
				// note: the https scheme.
				"https://127.0.0.1:%d%s",
				port,
				uri,
			))
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			attest.Equal(t, string(rb), msg)
			attest.NotZero(t, res.Header.Get(tlsFingerPrintKey))
		}

		{ // acme requests succeds.
			acmeUri := "/.well-known/acme-challenge/some-token"
			url := fmt.Sprintf(
				// note: acme request should be http(not https).
				//       it should also be to a domain(not an IP address).
				"http://localhost:%d%s",
				port-1,
				acmeUri,
			)
			res, err := client.Get(url)
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t,
				res.StatusCode,
				// Fails because the `acme.Handler()` will get called with a host like `localhost:38355`
				// and that host has no token configured for it.
				http.StatusInternalServerError,
			)
			attest.Subsequence(t, string(rb), "no such file or directory")
		}

		{ // redirect server
			res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port-1, uri))
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			attest.Equal(t, string(rb), msg)
		}

		{ // http2.
			tr2 := &http.Transport{
				// since we are using self-signed certificates, we need to skip verification.
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
				// using a non-zero `TLSClientConfig`(as above) disables http2.
				// so we have to force it.
				ForceAttemptHTTP2: true,
			}
			client2 := &http.Client{Transport: tr2}
			t.Cleanup(func() {
				// Without this, `uber/goleak` would report a leak.
				// see: https://github.com/uber-go/goleak/issues/87
				client2.CloseIdleConnections()
			})
			res, err := client2.Get(fmt.Sprintf(
				// note: the https scheme.
				"https://127.0.0.1:%d%s",
				port,
				uri,
			))
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			attest.Equal(t, string(rb), msg)
		}
	})

	t.Run("request body size", func(t *testing.T) {
		t.Parallel()

		trReqBody := &http.Transport{
			// since we are using self-signed certificates, we need to skip verification.
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: true},
			DisableCompression: true,
		}
		clientReqBody := &http.Client{Transport: trReqBody}
		t.Cleanup(func() {
			// Without this, `uber/goleak` would report a leak.
			// see: https://github.com/uber-go/goleak/issues/87
			clientReqBody.CloseIdleConnections()
		})

		port := tst.GetPort()
		uri := "/api"
		msg := "hello world"
		mx := mux.New(
			config.WithOpts("localhost", port, tst.SecretKey(), config.DirectIpStrategy, l),
			nil,
			mux.NewRoute(
				uri,
				mux.MethodPost,
				someServerTestHandler(msg),
			),
		)

		go func() {
			err := Run(
				mx,
				config.WithOpts(
					"localhost",
					port,
					tst.SecretKey(),
					config.DirectIpStrategy,
					l,
				),
			)
			attest.Ok(t, err)
		}()

		// await for the server to start.
		attest.Ok(t, tst.Ping(port))

		t.Run("smallSize", func(t *testing.T) {
			postMsg := strings.Repeat("a", int(config.DefaultMaxBodyBytes/100))
			body := strings.NewReader(postMsg)
			url := fmt.Sprintf("https://127.0.0.1:%d%s", port, uri)
			res, err := clientReqBody.Post(url, "text/plain", body)
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			attest.Equal(t, string(rb), msg)
		})

		t.Run("largeSize", func(t *testing.T) {
			postMsg := strings.Repeat("a", int(config.DefaultMaxBodyBytes*2))
			body := strings.NewReader(postMsg)

			url := fmt.Sprintf("https://127.0.0.1:%d%s", port, uri)
			req, err := http.NewRequest("POST", url, body)
			attest.Ok(t, err)
			req.ContentLength = int64(body.Len())
			req.Header.Set("Content-Type", "text/plain")
			req.Header.Set("Accept-Encoding", "identity")

			res, err := clientReqBody.Do(req)
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			// The error message is guaranteed by Go's compatibility promise.
			// see: https://github.com/golang/go/blob/go1.20.3/src/net/http/request.go#L1153-L1156
			errMsg := "request body too large"
			attest.Subsequence(t, string(rb), errMsg)
		})
	})

	t.Run("concurrency safe", func(t *testing.T) {
		t.Parallel()

		port := tst.GetPort()
		uri := "/api"
		msg := "hello world"
		mx := mux.New(
			config.WithOpts("localhost", port, tst.SecretKey(), config.DirectIpStrategy, l),
			nil,
			mux.NewRoute(
				uri,
				mux.MethodGet,
				someServerTestHandler(msg),
			),
		)

		go func() {
			err := Run(
				mx,
				config.WithOpts(
					"localhost",
					port,
					tst.SecretKey(),
					config.DirectIpStrategy,
					l,
				),
			)
			attest.Ok(t, err)
		}()

		// await for the server to start.
		attest.Ok(t, tst.Ping(port))

		runhandler := func() {
			res, err := client.Get(fmt.Sprintf("https://127.0.0.1:%d%s", port, uri)) // note: the https scheme.
			attest.Ok(t, err)

			defer res.Body.Close()
			rb, err := io.ReadAll(res.Body)
			attest.Ok(t, err)

			attest.Equal(t, res.StatusCode, http.StatusOK)
			attest.Equal(t, string(rb), msg)
		}

		wg := &sync.WaitGroup{}
		for rN := 0; rN <= 10; rN++ {
			wg.Go(func() {
				runhandler()
			})
		}
		wg.Wait()
	})
}

// shutdownServer is a server, started by calling [run], that is used to test shutdown.
type shutdownServer struct {
	httpsPort    uint16
	redirectPort uint16
	// stop has the same effect as sending a termination signal.
	stop context.CancelFunc
	// inFlight receives a value each time a request to `/slow` is being handled.
	inFlight chan struct{}
	// release lets the requests to `/slow` complete.
	release context.CancelFunc
	// done receives the result of [run].
	done chan error
}

func (s *shutdownServer) httpsUrl(uri string) string {
	return fmt.Sprintf("https://127.0.0.1:%d%s", s.httpsPort, uri)
}

func (s *shutdownServer) redirectUrl(uri string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", s.redirectPort, uri)
}

// get sends a request using a new connection. It returns the response body.
func (s *shutdownServer) get(url string) (string, error) {
	tr := &http.Transport{
		// since we are using self-signed certificates, we need to skip verification.
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		ForceAttemptHTTP2: true,
	}
	defer tr.CloseIdleConnections()

	res, err := (&http.Client{Transport: tr, Timeout: 20 * time.Second}).Get(url)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	rb, err := io.ReadAll(res.Body)
	return string(rb), err
}

// startSlow sends a request to `/slow` and waits until it is in-flight.
func (s *shutdownServer) startSlow(t *testing.T, url string) <-chan error {
	t.Helper()

	res := make(chan error, 1)
	go func() {
		_, err := s.get(url)
		res <- err
	}()

	select {
	case <-s.inFlight:
	case err := <-res:
		t.Fatalf("request to %s ended before it was in-flight: %v", url, err)
	}

	return res
}

// await waits for port to either accept or refuse connections.
// It is used instead of [tst.Ping] since that does not close its connections, and those delay shutdown.
func (s *shutdownServer) await(t *testing.T, port uint16, accept bool) {
	t.Helper()

	for range 100 {
		if isListening(port) == accept {
			return
		}
		// Polling often leaves many connections in TIME_WAIT. Their ports can not then be used by other tests.
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("port %d did not get to the state; accept=%v", port, accept)
}

func isListening(port uint16) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 1*time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// breakListener makes the listener on the given port to permanently fail with [unix.EINVAL].
func breakListener(t *testing.T, port uint16) {
	t.Helper()

	if runtime.GOOS != "linux" {
		t.Skip("needs /proc and the linux behaviour of shutdown(2) for listeners")
	}

	fds, err := os.ReadDir("/proc/self/fd")
	attest.Ok(t, err)

	for _, v := range fds {
		fd, err := strconv.Atoi(v.Name())
		attest.Ok(t, err)

		if ok, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ACCEPTCONN); err != nil || ok != 1 {
			continue
		}

		addr, err := unix.Getsockname(fd)
		if err != nil {
			continue
		}

		if a, ok := addr.(*unix.SockaddrInet4); ok && a.Port == int(port) {
			attest.Ok(t, unix.Shutdown(fd, unix.SHUT_RDWR))
			return
		}
	}
	t.Fatalf("found no listener for port %d", port)
}

// createTestCert is used since the certificate created by [config.WithOpts] is shared with,
// and can be deleted by, the tests of other packages.
func createTestCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()

	ts := httptest.NewTLSServer(nil)
	defer ts.Close()
	cert := ts.TLS.Certificates[0]

	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	attest.Ok(t, err)

	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	attest.Ok(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600))
	attest.Ok(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))

	return certFile, keyFile
}

func TestShutdown(t *testing.T) {
	t.Parallel()

	l := log.New(context.Background(), &bytes.Buffer{}, 500)
	certFile, keyFile := createTestCert(t)

	const (
		// returnTimeout is the maximum duration to wait for `run` to return.
		returnTimeout = 20 * time.Second
		// never is longer than returnTimeout. Thus a test fails if `run` waits for a duration that is set to it.
		never = 10 * time.Minute
	)

	tests := []struct {
		name            string
		drainDuration   time.Duration
		shutdownTimeout time.Duration
		// These ports are already in use when the server starts.
		httpsPortInUse    bool
		redirectPortInUse bool
		stopBeforeStart   bool
		// act is called after the server is started.
		act     func(t *testing.T, s *shutdownServer)
		wantErr error
	}{
		{
			name:            "in-flight requests complete",
			drainDuration:   1 * time.Second,
			shutdownTimeout: never,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.httpsPort, true)
				s.await(t, s.redirectPort, true)
				httpsRes := s.startSlow(t, s.httpsUrl("/slow"))
				redirectRes := s.startSlow(t, s.redirectUrl("/slow"))

				s.stop()

				{ // new requests are served during the drain duration.
					proto, err := s.get(s.httpsUrl("/"))
					attest.Ok(t, err)
					attest.Equal(t, proto, "HTTP/2.0")

					proto, err = s.get(s.redirectUrl("/"))
					attest.Ok(t, err)
					attest.Equal(t, proto, "HTTP/1.1")
				}

				s.await(t, s.httpsPort, false)
				s.await(t, s.redirectPort, false)
				select {
				case err := <-s.done:
					t.Fatalf("run returned while requests are in-flight: %v", err)
				case <-time.After(200 * time.Millisecond):
				}

				s.release()
				attest.Ok(t, <-httpsRes)
				attest.Ok(t, <-redirectRes)
			},
		},
		{
			name:            "stuck https request is cut off",
			shutdownTimeout: 200 * time.Millisecond,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.httpsPort, true)
				res := s.startSlow(t, s.httpsUrl("/slow"))
				s.stop()
				attest.Error(t, <-res)
			},
			wantErr: context.DeadlineExceeded,
		},
		{
			name:            "stuck redirect request is cut off",
			shutdownTimeout: 200 * time.Millisecond,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.redirectPort, true)
				res := s.startSlow(t, s.redirectUrl("/slow"))
				s.stop()
				attest.Error(t, <-res)
			},
			wantErr: context.DeadlineExceeded,
		},
		{
			name:            "signal before start",
			shutdownTimeout: never,
			stopBeforeStart: true,
			act:             func(t *testing.T, s *shutdownServer) {},
		},
		{
			name:            "https port in use",
			drainDuration:   never,
			shutdownTimeout: never,
			httpsPortInUse:  true,
			act:             func(t *testing.T, s *shutdownServer) {},
			wantErr:         unix.EADDRINUSE,
		},
		{
			name:              "redirect port in use",
			shutdownTimeout:   never,
			redirectPortInUse: true,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.httpsPort, true)
				_, err := s.get(s.httpsUrl("/"))
				attest.Ok(t, err)
				s.stop()
			},
		},
		{
			name:            "https failure while running returns at once",
			drainDuration:   never,
			shutdownTimeout: never,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.httpsPort, true)
				res := s.startSlow(t, s.httpsUrl("/slow"))
				breakListener(t, s.httpsPort)
				attest.Error(t, <-res)
			},
			wantErr: unix.EINVAL,
		},
		{
			name:            "https failure during drain returns at once",
			drainDuration:   never,
			shutdownTimeout: never,
			act: func(t *testing.T, s *shutdownServer) {
				s.await(t, s.httpsPort, true)
				s.stop()
				_, err := s.get(s.httpsUrl("/"))
				attest.Ok(t, err)
				breakListener(t, s.httpsPort)
			},
			wantErr: unix.EINVAL,
		},
	}

	// The server sets SO_REUSEPORT. Thus if two tests got the same port, they would receive each other's connections.
	usedPorts := map[uint16]bool{}
	getPort := func() uint16 {
		for {
			if p := tst.GetPort(); !usedPorts[p] {
				usedPorts[p] = true
				return p
			}
		}
	}

	for _, tt := range tests {
		httpsPort := getPort()
		// The default, httpsPort-1, is often in use by the outgoing connections of tests.
		redirectPort := getPort()

		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := config.WithOpts("localhost", httpsPort, tst.SecretKey(), config.DirectIpStrategy, l)
			o.HttpPort = fmt.Sprintf(":%d", redirectPort)
			o.Tls.CertFile, o.Tls.KeyFile = certFile, keyFile
			o.DrainDuration, o.ShutdownTimeout = tt.drainDuration, tt.shutdownTimeout
			// These should not affect requests to `/slow`.
			o.ReadTimeout, o.WriteTimeout = never, never

			inUse := []net.Listener{}
			for p, ok := range map[uint16]bool{httpsPort: tt.httpsPortInUse, redirectPort: tt.redirectPortInUse} {
				if ok {
					ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
					attest.Ok(t, err)
					defer ln.Close()
					inUse = append(inUse, ln)
				}
			}

			sigCtx, stop := context.WithCancel(context.Background())
			defer stop()
			releaseCtx, release := context.WithCancel(context.Background())
			defer release()

			s := &shutdownServer{
				httpsPort:    httpsPort,
				redirectPort: redirectPort,
				stop:         stop,
				inFlight:     make(chan struct{}, 1),
				release:      release,
				done:         make(chan error, 1),
			}
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/slow" {
					s.inFlight <- struct{}{}
					<-releaseCtx.Done()
					if r.Context().Err() != nil {
						// The context of an in-flight request should not be cancelled during a graceful shutdown.
						panic(http.ErrAbortHandler)
					}
				}
				fmt.Fprint(w, r.Proto)
			})

			if tt.stopBeforeStart {
				s.stop()
			}
			go func() { s.done <- run(sigCtx, h, o) }()
			tt.act(t, s)

			select {
			case err := <-s.done:
				if tt.wantErr == nil {
					attest.Ok(t, err)
				} else {
					attest.ErrorIs(t, err, tt.wantErr)
				}
			case <-time.After(returnTimeout):
				t.Fatalf("run did not return within %s", returnTimeout)
			}

			for _, ln := range inUse {
				attest.Ok(t, ln.Close())
			}
			attest.False(t, isListening(httpsPort))
			attest.False(t, isListening(redirectPort))
		})
	}
}

func benchmarkServerHandler(msg string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, msg)
	}
}

var result int //nolint:gochecknoglobals

func BenchmarkServer(b *testing.B) {
	// This benchmarks the server end-to-end.
	// For example we can use it to see the effect of tls fingerprinting on requests throughput/latency.
	//

	l := log.New(context.Background(), &bytes.Buffer{}, 500)

	handler := benchmarkServerHandler("helloWorld")
	port := tst.GetPort()

	go func() {
		time.Sleep(1 * time.Second)
		err := Run(
			handler,
			config.WithOpts(
				"localhost",
				port,
				tst.SecretKey(),
				config.DirectIpStrategy,
				l,
			),
		)
		attest.Ok(b, err)
	}()

	// await for the server to start.
	attest.Ok(b, tst.Ping(port))

	b.ResetTimer()
	b.ReportAllocs()

	for _, disableKeepAlive := range [2]bool{true, false} {
		b.Run(fmt.Sprintf("DisableKeepAlives: %v", disableKeepAlive), func(b *testing.B) {
			tr := &http.Transport{
				// see: http.DefaultTransport
				DisableKeepAlives: disableKeepAlive,

				// since we are using self-signed certificates, we need to skip verification.
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
				// using a non-zero `TLSClientConfig`(as above) disables http2.
				// so we have to force it.
				ForceAttemptHTTP2: true,
			}
			c := &http.Client{Transport: tr}
			url := fmt.Sprintf("https://localhost:%d", port)
			var count int64 = 0
			var r int

			b.ResetTimer()
			for range b.N {
				// The loop body is executed b.N times total across all goroutines.
				res, err := c.Get(url)
				attest.Ok(b, err)

				_, _ = io.Copy(io.Discard, res.Body)
				res.Body.Close()

				attest.Equal(b, res.StatusCode, http.StatusOK)
				atomic.AddInt64(&count, 1)
				r = res.StatusCode
			}
			b.ReportMetric(float64(count)/b.Elapsed().Seconds(), "req/s")

			// always store the result to a package level variable
			// so the compiler cannot eliminate the Benchmark itself.
			result = r
		})
	}
}
