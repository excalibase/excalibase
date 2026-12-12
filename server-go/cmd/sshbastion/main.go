// Command sshbastion is the EXC-966 SSH bastion: public-key login and
// direct-tcpip forwards only. The control-plane key list, authorize call,
// report sink, deny-list and recheck are not wired yet, so this build logs
// nobody in and opens nothing; the dialer is the real one.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
	"golang.org/x/crypto/ssh"
)

const (
	envHostKeyFile = "SSH_BASTION_HOST_KEY_FILE"
	envListenAddr  = "SSH_BASTION_LISTEN_ADDR"
	// envServiceCIDRs is the cluster's Service range, comma separated (one
	// per IP family); a granted address must resolve inside it.
	envServiceCIDRs = "SSH_BASTION_SERVICE_CIDRS"
	// envNodeCIDRs are the cluster's node addresses, comma separated: a
	// connection from one means the client address was lost on the way.
	envNodeCIDRs = "SSH_BASTION_NODE_CIDRS"
	// envHealthAddr, when set, serves /healthz and /readyz there.
	envHealthAddr     = "SSH_BASTION_HEALTH_ADDR"
	defaultListenAddr = ":2222"
	healthReadTimeout = 5 * time.Second
	maxHostKeyBytes   = 16 << 10
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, net.Listen); err != nil {
		fmt.Fprintln(os.Stderr, "sshbastion:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, getenv func(string) string, listen func(network, address string) (net.Listener, error)) error {
	hostKey, err := loadHostKey(getenv(envHostKeyFile))
	if err != nil {
		return err
	}
	cidrs, err := parseServiceCIDRs(getenv(envServiceCIDRs))
	if err != nil {
		return err
	}
	nodes, err := parseCIDRs(envNodeCIDRs, getenv(envNodeCIDRs), false)
	if err != nil {
		return err
	}
	dialer, err := sshbastion.NewServiceDialer(sshbastion.ServiceDialerConfig{ServiceCIDRs: cidrs})
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	server, err := sshbastion.New(sshbastion.Config{
		HostKey: hostKey, Keys: noKeys{}, Authorizer: refuseAll{}, Dialer: dialer, Reports: unsentReports{}, Logger: logger,
		DenyList: unpulledDenyList{}, Events: unsentReports{}, Rechecker: unansweredRecheck{}, NodeCIDRs: nodes,
	})
	if err != nil {
		return err
	}
	addr := getenv(envListenAddr)
	if addr == "" {
		addr = defaultListenAddr
	}
	ln, err := listen("tcp", addr)
	if err != nil {
		return err
	}
	if healthAddr := getenv(envHealthAddr); healthAddr != "" {
		if err := serveHealth(ctx, listen, healthAddr, server); err != nil {
			_ = ln.Close()
			return err
		}
	}
	logger.Warn("no control plane wired: every login and every forward is refused", "addr", addr)
	return server.Serve(ctx, ln)
}

// serveHealth answers /healthz and /readyz on addr until ctx ends.
func serveHealth(ctx context.Context, listen func(network, address string) (net.Listener, error), addr string, server *sshbastion.Server) error {
	ln, err := listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("health listener: %w", err)
	}
	health := &http.Server{Handler: sshbastion.HealthHandler(server), ReadHeaderTimeout: healthReadTimeout}
	go func() { _ = health.Serve(ln) }()
	context.AfterFunc(ctx, func() { _ = health.Close() })
	return nil
}

// loadHostKey reads one unencrypted Ed25519 host key in OpenSSH format.
func loadHostKey(path string) (ssh.Signer, error) {
	if path == "" {
		return nil, fmt.Errorf("%s is not set", envHostKeyFile)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	if info.Size() > maxHostKeyBytes {
		return nil, errors.New("host key: file too large")
	}
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("host key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(pemBytes)
	if err != nil {
		return nil, errors.New("host key: not a readable private key")
	}
	if signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("host key: must be Ed25519")
	}
	return signer, nil
}

// noKeys knows no key, so no login succeeds.
type noKeys struct{}

func (noKeys) KeyIDFor(string) (string, bool) { return "", false }

var errNotWired = errors.New("the control plane is not wired into this build")

// refuseAll refuses every open (fail closed).
type refuseAll struct{}

func (refuseAll) Authorize(context.Context, sshbastion.AuthorizeRequest) (sshbastion.Grant, error) {
	return sshbastion.Grant{}, errNotWired
}

// unsentReports sends nothing; with no authorizer wired there is no session to report.
type unsentReports struct{}

func (unsentReports) SendCloses(context.Context, []sshbastion.CloseReport) error {
	return errNotWired
}

func (unsentReports) SendEvents(context.Context, []sshbastion.EventReport) error {
	return errNotWired
}

// unpulledDenyList has nothing to serve; the copy stays empty.
type unpulledDenyList struct{}

func (unpulledDenyList) DenyAfter(context.Context, string) (sshbastion.DenyPage, error) {
	return sshbastion.DenyPage{}, errNotWired
}

// unansweredRecheck misses every recheck, so a tunnel could never outlast
// three intervals; with no authorizer wired none opens anyway.
type unansweredRecheck struct{}

func (unansweredRecheck) Recheck(context.Context, []string) ([]string, error) {
	return nil, errNotWired
}

// parseServiceCIDRs reads the cluster's Service range: a comma-separated list
// of prefixes, at least one.
func parseServiceCIDRs(value string) ([]netip.Prefix, error) {
	return parseCIDRs(envServiceCIDRs, value, true)
}

// parseCIDRs reads a comma-separated list of prefixes named by env; required
// refuses an empty list.
func parseCIDRs(env, value string, required bool) ([]netip.Prefix, error) {
	var cidrs []netip.Prefix
	for _, field := range strings.Split(value, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(field)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR", env, field)
		}
		cidrs = append(cidrs, prefix)
	}
	if len(cidrs) == 0 && required {
		return nil, fmt.Errorf("%s is not set", env)
	}
	return cidrs, nil
}
