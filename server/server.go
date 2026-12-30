// Package server provides HTTP server implementation.
// The server provided in here is opinionated and comes with good defaults.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/komuw/ong/automax"
	"github.com/komuw/ong/config"
	"github.com/komuw/ong/internal/acme"
	"github.com/komuw/ong/internal/finger"
	"github.com/komuw/ong/internal/octx"
	"github.com/komuw/ong/log"
	"github.com/komuw/ong/middleware"
	"github.com/komuw/ong/mux"

	"golang.org/x/sys/unix" // syscall package is deprecated
)

// Run creates a http server, starts the server on a network address and then calls Serve to handle requests on incoming connections.
//
// It sets up a server with the parameters provided by o.
// If the Opts supplied include a certificate and key, the server will accept https traffic and also automatically handle http->https redirect.
// Likewise, if the Opts include an acmeEmail address, the server will accept https traffic and automatically handle http->https redirect.
//
// The server shuts down cleanly after receiving any termination signal.
// Run returns once in-flight requests have completed, or with an error if they do not complete within the shutdown timeout.
func Run(h http.Handler, o config.Opts) error {
	sigCtx, stop := signal.NotifyContext(context.Background(), unix.SIGTERM, unix.SIGINT, unix.SIGQUIT, unix.SIGHUP)
	defer stop()

	return run(sigCtx, h, o)
}

// run is like [Run], except that it shuts down when sigCtx is cancelled.
func run(sigCtx context.Context, h http.Handler, o config.Opts) error {
	_ = automax.SetMem()

	{ // Add handlers.
		if m, ok := h.(mux.Muxer); ok {
			{ // 1. Add ACME route handler.
				// Support for acme certificate manager needs to be added in three places:
				// (a) In http middlewares.
				// (b) In http server.
				// (c) In http multiplexer.
				const acmeChallengeURI = "/.well-known/acme-challenge/:token"
				if err := m.Unwrap().AddRoute(
					mux.NewRoute(
						acmeChallengeURI,
						mux.MethodAll,
						acme.Handler(m),
					),
				); err != nil {
					return fmt.Errorf("ong/server: unable to add ACME handler: %w", err)
				}
			}

			{ // 2. Add pprof route handler.
				basicAuth, errA := middleware.BasicAuth(
					pprofHandler(o),
					"admin",
					string(o.SecretKey),
				)
				if errA != nil {
					return fmt.Errorf("ong/server: unable to add pprof handler: %w", errA)
				}

				if errB := m.Unwrap().AddRoute(
					mux.NewRoute(
						"/debug/pprof",
						mux.MethodAll,
						basicAuth,
					),
				); errB != nil {
					return fmt.Errorf("ong/server: unable to add pprof handler: %w", errB)
				}

				if errC := m.Unwrap().AddRoute(
					mux.NewRoute(
						"/debug/pprof/:part",
						mux.MethodAll,
						basicAuth,
					),
				); errC != nil {
					return fmt.Errorf("ong/server: unable to add pprof handler: %w", errC)
				}
			}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	tlsConf, errTc := getTlsConfig(o)
	if errTc != nil {
		return errTc
	}

	// srv serves both the https and the redirect listeners.
	// For HTTP/2 to work irrespective of which one is served first, TLSConfig.NextProtos has to contain "h2".
	srv := &http.Server{
		Addr:      o.ServerPort,
		TLSConfig: tlsConf,

		// 1. https://blog.simon-frey.eu/go-as-in-golang-standard-net-http-config-will-break-your-production
		// 2. https://blog.cloudflare.com/exposing-go-on-the-internet/
		// 3. https://blog.cloudflare.com/the-complete-guide-to-golang-net-http-timeouts/
		// 4. https://github.com/golang/go/issues/27375
		Handler: http.MaxBytesHandler(
			h,
			int64(o.MaxBodyBytes), // limit in bytes.
		),
		// http.TimeoutHandler does not implement [http.ResponseController] so we no longer use it.

		ReadHeaderTimeout: o.ReadHeaderTimeout,
		ReadTimeout:       o.ReadTimeout,
		WriteTimeout:      o.WriteTimeout,
		IdleTimeout:       o.IdleTimeout,
		ErrorLog:          slog.NewLogLogger(o.Logger.Handler(), o.ServerLogLevel),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			tConn, ok := c.(*tls.Conn)
			if !ok {
				return ctx
			}

			conn, ok := tConn.NetConn().(*fingerConn)
			if !ok {
				return ctx
			}

			fPrint := conn.fingerprint.Load()
			if fPrint == nil {
				fPrint = &finger.Print{}
				conn.fingerprint.CompareAndSwap(nil, fPrint)
			}
			return context.WithValue(ctx, octx.FingerPrintCtxKey, fPrint)
		},
	}

	listener, err := listenerConfig().Listen(ctx, o.Network, o.ServerAddress)
	if err != nil {
		return err
	}
	defer listener.Close()

	logger := slog.NewLogLogger(o.Logger.Handler(), log.LevelImmediate)

	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(
		func() {
			redirectAddr := fmt.Sprintf("%s%s", o.Host, o.HttpPort)
			redirectListener, errL := listenerConfig().Listen(ctx, "tcp", redirectAddr)
			if errL != nil {
				o.Logger.Error("redirect server, unable to create listener", "error", errL)
				return
			}

			logger.Printf("redirect server listening at %s", redirectAddr)
			if errR := srv.Serve(redirectListener); !errors.Is(errR, http.ErrServerClosed) {
				o.Logger.Error("redirect server error", "error", errR)
			}
		},
	)

	shutdownErr := make(chan error, 1)
	stopShutdown := context.AfterFunc(
		sigCtx,
		func() {
			logger.Println("server got shutdown signal.",
				"cause =", fmt.Sprintf("%v.", context.Cause(sigCtx)),
				"drainDuration =", o.DrainDuration.String()+".",
				"shutdownTimeout =", o.ShutdownTimeout.String(),
			)

			// If your app is running in kubernetes(k8s), if a pod is deleted;
			// (a) it gets deleted from service endpoints.
			// (b) it receives a SIGTERM from kubelet.
			// (a) & (b) are done concurrently. Thus (b) can occur before (a);
			// if that is the case; your app will shutdown while k8s is still sending traffic to it.
			// This wait here, minimizes the duration of that race condition.
			// - https://twitter.com/ProgrammerDude/status/1660238268863066114
			// - https://twitter.com/thockin/status/1560398974929973248
			time.Sleep(o.DrainDuration)

			// This should not be derived from ctx, which is the base context of in-flight requests.
			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), o.ShutdownTimeout)
			defer shutdownCancel()
			shutdownErr <- srv.Shutdown(shutdownCtx)
		},
	)
	defer stopShutdown()

	logger.Printf("https server listening at %s", o.ServerAddress)
	errS := srv.ServeTLS(
		&fingerListener{listener},
		// use empty cert & key. they will be picked from `srv.TLSConfig`
		"", "",
	)
	if errors.Is(errS, http.ErrServerClosed) {
		// ServeTLS returns as soon as Shutdown is called. Wait for in-flight requests to complete.
		errS = <-shutdownErr
	}
	if errS != nil {
		return fmt.Errorf("ong/server: %w", errors.Join(errS, srv.Close()))
	}

	return errS
}

// listenerConfig creates a net listener config that reuses address and port.
// This is essential in order to be able to carry out zero-downtime deploys.
func listenerConfig() *net.ListenConfig {
	return &net.ListenConfig{
		Control: func(network, address string, conn syscall.RawConn) error {
			return conn.Control(func(descriptor uintptr) {
				// When a SO_REUSEPORT listener closes, linux resets the connections that are still waiting in that listener's accept queue.
				// Those clients see a connection reset during the switch.
				// You can set `net.ipv4.tcp_migrate_req=1`, which moves those connections to the remaining listener instead.

				_ = unix.SetsockoptInt(
					int(descriptor),
					unix.SOL_SOCKET,
					// go vet will complain if we used syscall.SO_REUSEPORT, even though it would work.
					// this is because Go considers syscall pkg to be frozen. The same goes for syscall.SetsockoptInt
					// so we use x/sys/unix
					// see: https://github.com/golang/go/issues/26771
					unix.SO_REUSEPORT,
					1,
				)
				_ = unix.SetsockoptInt(
					int(descriptor),
					unix.SOL_SOCKET,
					unix.SO_REUSEADDR,
					1,
				)
			})
		},
	}
}
