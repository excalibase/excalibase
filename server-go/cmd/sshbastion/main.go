// Command sshbastion is the EXC-966 SSH bastion: public-key login and
// direct-tcpip forwards only. The control-plane key list, authorize call and
// report sink are not wired yet, so this build logs nobody in and opens
// nothing; the dialer is the real one.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
	"golang.org/x/crypto/ssh"
)

const (
	envHostKeyFile = "SSH_BASTION_HOST_KEY_FILE"
	envListenAddr  = "SSH_BASTION_LISTEN_ADDR"
	// envServiceCIDRs is the cluster's Service range, comma separated (one
	// per IP family); a granted address must resolve inside it.
	envServiceCIDRs   = "SSH_BASTION_SERVICE_CIDRS"
	defaultListenAddr = ":2222"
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
	dialer, err := sshbastion.NewServiceDialer(sshbastion.ServiceDialerConfig{ServiceCIDRs: cidrs})
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	server, err := sshbastion.New(sshbastion.Config{
		HostKey: hostKey, Keys: noKeys{}, Authorizer: refuseAll{}, Dialer: dialer, Reports: unsentReports{}, Logger: logger,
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
	logger.Warn("no control plane wired: every login and every forward is refused", "addr", addr)
	return server.Serve(ctx, ln)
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

// parseServiceCIDRs reads a comma-separated list of prefixes, at least one.
func parseServiceCIDRs(value string) ([]netip.Prefix, error) {
	var cidrs []netip.Prefix
	for _, field := range strings.Split(value, ",") {
		field = strings.TrimSpace(field)
		if field == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(field)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR", envServiceCIDRs, field)
		}
		cidrs = append(cidrs, prefix)
	}
	if len(cidrs) == 0 {
		return nil, fmt.Errorf("%s is not set", envServiceCIDRs)
	}
	return cidrs, nil
}
