// Command s3gateway is the S3 endpoint (EXC-630, ADR 0044): it verifies SigV4
// requests and serves a project's buckets to any S3 client. It has no
// database, vault or object-store credentials; everything comes from the
// control plane over its S3 gateway routes.
//
//	FEATURE_S3               must be exactly "true"; otherwise the process exits without listening
//	PROVISIONING_URL         the control plane's internal address (required)
//	S3_GATEWAY_TOKEN_FILE    file holding the svc-s3gateway token, read on every call (or S3_GATEWAY_TOKEN)
//	S3_GATEWAY_LISTEN        listen address (default :8333)
//	S3_PUBLIC_HOST           the host clients use, so virtual-host style can be refused (optional)
//	TRUSTED_PROXIES          comma-separated CIDRs whose X-Forwarded-For is believed; required behind a
//	                         load balancer or proxy, or every client shares the balancer's failure budget
//	S3_GATEWAY_DIRECT        must be exactly "true" when TRUSTED_PROXIES is empty, saying clients reach the
//	                         gateway directly; without either the gateway refuses to start
//	S3_GATEWAY_NETWORK_FAILURES and S3_GATEWAY_KEY_FAILURES  bad signatures per 5 minutes per
//	                         network and per access key id (defaults 60 and 200)
//	S3_GATEWAY_MAX_IN_FLIGHT requests served at once (default 256)
//	S3_GATEWAY_PER_KEY_IN_FLIGHT requests one access key may have at once (default a eighth of the above)
//	S3_GATEWAY_WRITE_STALL_SECONDS how long a client may take to accept one chunk before the transfer
//	                         is cut (default 30)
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/memlimit"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
)

var errFlagOff = errors.New("FEATURE_S3 is not \"true\": the S3 gateway is off and listens on nothing")

const shutdownGrace = 30 * time.Second

type config struct {
	listen, provisioningURL, publicHost  string
	token                                func() (string, error)
	trusted                              []*net.IPNet
	networkFailures, keyFailures, flight int
	perKey, writeStallSeconds            int
}

func loadConfig(getenv func(string) string) (config, error) {
	cfg := config{listen: getenv("S3_GATEWAY_LISTEN"), provisioningURL: getenv("PROVISIONING_URL"), publicHost: getenv("S3_PUBLIC_HOST")}
	if cfg.listen == "" {
		cfg.listen = ":8333"
	}
	if cfg.provisioningURL == "" {
		return cfg, errors.New("PROVISIONING_URL is required")
	}
	if err := cfg.readToken(getenv); err != nil {
		return cfg, err
	}
	var err error
	if cfg.trusted, err = clientaddr.ParseTrustedProxies(getenv("TRUSTED_PROXIES")); err != nil {
		return cfg, fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	if len(cfg.trusted) == 0 && getenv("S3_GATEWAY_DIRECT") != "true" {
		return cfg, errors.New("TRUSTED_PROXIES is required behind a load balancer or proxy; set S3_GATEWAY_DIRECT=true only if clients connect to the gateway directly")
	}
	for name, into := range map[string]*int{
		"S3_GATEWAY_NETWORK_FAILURES": &cfg.networkFailures, "S3_GATEWAY_KEY_FAILURES": &cfg.keyFailures, "S3_GATEWAY_MAX_IN_FLIGHT": &cfg.flight,
		"S3_GATEWAY_PER_KEY_IN_FLIGHT": &cfg.perKey, "S3_GATEWAY_WRITE_STALL_SECONDS": &cfg.writeStallSeconds,
	} {
		if raw := getenv(name); raw != "" {
			if *into, err = strconv.Atoi(raw); err != nil || *into < 1 {
				return cfg, fmt.Errorf("%s must be a positive number", name)
			}
		}
	}
	return cfg, nil
}

func (c *config) readToken(getenv func(string) string) error {
	if file := getenv("S3_GATEWAY_TOKEN_FILE"); file != "" {
		c.token = func() (string, error) {
			raw, err := os.ReadFile(file)
			return strings.TrimSpace(string(raw)), err
		}
		return nil
	}
	literal := getenv("S3_GATEWAY_TOKEN")
	if literal == "" {
		return errors.New("S3_GATEWAY_TOKEN_FILE or S3_GATEWAY_TOKEN is required")
	}
	c.token = func() (string, error) { return literal, nil }
	return nil
}

func run(ctx context.Context, getenv func(string) string, listen func(network, address string) (net.Listener, error)) error {
	if getenv("FEATURE_S3") != "true" {
		return errFlagOff
	}
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	control, err := s3gateway.NewHTTPControl(cfg.provisioningURL, cfg.token)
	if err != nil {
		return err
	}
	server := s3gateway.New(s3gateway.Config{
		Control: control, PublicHost: cfg.publicHost, Trusted: cfg.trusted, InFlight: cfg.flight, PerKeyInFlight: cfg.perKey,
		WriteStall: time.Duration(cfg.writeStallSeconds) * time.Second,
		Failures:   s3gateway.NewFailures(ratelimit.NewMemory(), cfg.networkFailures, cfg.keyFailures),
		Store:      &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 30 * time.Second, MaxIdleConnsPerHost: 32}},
	}).HTTPServer(cfg.listen)
	listener, err := listen("tcp", cfg.listen)
	if err != nil {
		return err
	}
	log.Printf("s3 gateway listening on %s", listener.Addr())
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	return server.Shutdown(stopCtx)
}

func main() {
	memlimit.Apply(80, os.Getenv("GOMEMLIMIT"))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if err := run(ctx, os.Getenv, net.Listen); err != nil {
		log.Fatalf("s3 gateway: %v", err)
	}
}
