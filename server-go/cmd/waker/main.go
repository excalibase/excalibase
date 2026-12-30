// Command excalibase-waker runs on every server (EXC-995). It listens on the
// public ports of the server's sleeping serverless databases and wakes one
// when a client arrives, then hands the client over to it.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/httplimit"
	"github.com/excalibase/provisioning-poc/internal/waker"
)

const (
	defaultTokenFile  = "/var/run/secrets/excalibase-waker/token"
	defaultHealthAddr = ":8090"
	// controlPlaneTimeout outlasts the control plane's own wake budget.
	controlPlaneTimeout = 110 * time.Second
	dialTimeout         = 5 * time.Second
)

var wakerBounds = waker.Config{
	Poll: time.Second, Hold: 90 * time.Second, Retry: time.Second, Grace: 30 * time.Second,
	PerPort: 32, Total: 1024,
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	base := os.Getenv("CONTROL_PLANE_URL")
	if base == "" {
		return errors.New("excalibase-waker: CONTROL_PLANE_URL is required")
	}
	plane := waker.NewHTTPControlPlane(base, envOr("WAKER_TOKEN_FILE", defaultTokenFile), &http.Client{Timeout: controlPlaneTimeout})
	cfg := wakerBounds
	cfg.Listen = func(port int) (net.Listener, error) { return net.Listen("tcp", fmt.Sprintf(":%d", port)) }
	cfg.Dial = func(ctx context.Context, address string) (net.Conn, error) {
		dialer := net.Dialer{Timeout: dialTimeout}
		return dialer.DialContext(ctx, "tcp", address)
	}
	w, err := waker.New(plane, cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	health := &http.Server{Addr: envOr("WAKER_HEALTH_ADDR", defaultHealthAddr), Handler: healthHandler(), ReadHeaderTimeout: httplimit.HeaderTime, MaxHeaderBytes: httplimit.HeaderBytes}
	go func() {
		if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("excalibase-waker: health: %v", err)
		}
	}()
	log.Print("excalibase-waker: listening for the routed ports")
	w.Run(ctx)
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return health.Shutdown(shutdown)
}

func healthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	return mux
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
