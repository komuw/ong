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
	"os"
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
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGTERM, unix.SIGINT, unix.SIGQUIT, unix.SIGHUP)
	defer signal.Stop(sigs)

	return run(h, o, sigs)
}

// run is like [Run], except that it shuts down when it receives from sigs.
func run(h http.Handler, o config.Opts, sigs <-chan os.Signal) error {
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

	mainSrv := &http.Server{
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

	redirectSrv := &http.Server{
		Addr:              fmt.Sprintf("%s%s", o.Host, o.HttpPort),
		Handler:           mainSrv.Handler,
		ReadHeaderTimeout: o.ReadHeaderTimeout,
		ReadTimeout:       o.ReadTimeout,
		WriteTimeout:      o.WriteTimeout,
		IdleTimeout:       o.IdleTimeout,
		ErrorLog:          slog.NewLogLogger(o.Logger.Handler(), o.ServerLogLevel),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}

	redirectDone := make(chan struct{})
	go func() {
		defer close(redirectDone)
		serveRedirect(ctx, redirectSrv, o)
	}()

	serveErr := make(chan error, 1)
	go func() { serveErr <- serve(ctx, mainSrv, o) }()

	select {
	case err := <-serveErr:
		err = errors.Join(err, mainSrv.Close(), redirectSrv.Close())
		<-redirectDone
		return err
	case sigCaught := <-sigs:
		slog.NewLogLogger(o.Logger.Handler(), log.LevelImmediate).Println("server got shutdown signal.",
			"signal =", fmt.Sprintf("%v.", sigCaught),
			"drainDuration =", o.DrainDuration.String()+".",
			"shutdownTimeout =", o.ShutdownTimeout.String(),
		)
	}

	// If your app is running in kubernetes(k8s), if a pod is deleted;
	// (a) it gets deleted from service endpoints.
	// (b) it receives a SIGTERM from kubelet.
	// (a) & (b) are done concurrently. Thus (b) can occur before (a);
	// if that is the case; your app will shutdown while k8s is still sending traffic to it.
	// This wait here, minimizes the duration of that race condition.
	// - https://twitter.com/ProgrammerDude/status/1660238268863066114
	// - https://twitter.com/thockin/status/1560398974929973248
	select {
	case err := <-serveErr:
		err = errors.Join(err, mainSrv.Close(), redirectSrv.Close())
		<-redirectDone
		return err
	case <-time.After(o.DrainDuration):
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(
		// This should not be derived from ctx, which is the base context of in-flight requests.
		context.Background(), o.ShutdownTimeout,
	)
	defer shutdownCancel()

	err := shutdown(shutdownCtx, mainSrv, redirectSrv)
	<-redirectDone
	if errS := <-serveErr; !errors.Is(errS, http.ErrServerClosed) {
		err = errors.Join(err, errS)
	}
	if err != nil {
		o.Logger.Error("server shutdown error", "error", err)
		return err
	}

	return nil
}

// shutdown gracefully shuts down srvs concurrently and waits for them.
// Those that have not shutdown by the time ctx expires are closed forcefully.
func shutdown(ctx context.Context, srvs ...*http.Server) error {
	errs := make([]error, len(srvs))
	wg := &sync.WaitGroup{}
	for i, srv := range srvs {
		wg.Go(func() {
			if err := srv.Shutdown(ctx); err != nil {
				errs[i] = fmt.Errorf("ong/server: unable to gracefully shutdown server at %s: %w", srv.Addr, errors.Join(err, srv.Close()))
			}
		})
	}
	wg.Wait()

	return errors.Join(errs...)
}

// serveRedirect serves HTTP(non-tls) traffic.
func serveRedirect(ctx context.Context, srv *http.Server, o config.Opts) {
	l, err := listenerConfig().Listen(ctx, "tcp", srv.Addr)
	if err != nil {
		o.Logger.Error("redirect server, unable to create listener", "error", err)
		return
	}

	slog.NewLogLogger(o.Logger.Handler(), log.LevelImmediate).Printf("redirect server listening at %s", srv.Addr)
	if errS := srv.Serve(l); !errors.Is(errS, http.ErrServerClosed) {
		o.Logger.Error("unable to start redirect server", "error", errS)
	}
}

// serve serves HTTPS(tls) traffic.
func serve(ctx context.Context, srv *http.Server, o config.Opts) error {
	l, err := listenerConfig().Listen(ctx, o.Network, o.ServerAddress)
	if err != nil {
		return err
	}

	slog.NewLogLogger(o.Logger.Handler(), log.LevelImmediate).Printf("https server listening at %s", o.ServerAddress)
	return srv.ServeTLS(
		&fingerListener{l},
		// use empty cert & key. they will be picked from `srv.TLSConfig`
		"",
		"",
	)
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
