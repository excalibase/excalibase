// Command sshbastion is the EXC-966 SSH bastion: public-key login and
// direct-tcpip forwards only. Everything it knows comes from the control
// plane with its one service token: the host key at start, the key list by
// pull, and each open, recheck and close by call. Any of those failing
// refuses (see docs/ssh-bastion.md for the settings).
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
	"github.com/excalibase/provisioning-poc/internal/sshbastion/cpclient"
	"golang.org/x/crypto/ssh"
)

const (
	envListenAddr = "SSH_BASTION_LISTEN_ADDR"
	// envServiceCIDRs is the cluster's Service range, comma separated (one
	// per IP family); a granted address must resolve inside it.
	envServiceCIDRs = "SSH_BASTION_SERVICE_CIDRS"
	// envControlPlaneURL is the control plane's in-cluster listener.
	envControlPlaneURL = "PROVISIONING_URL"
	// envTokenFile holds the svc-ssh-bastion token, read on every call;
	// envToken is the token itself when no file is mounted.
	envToken              = "SSH_BASTION_TOKEN"
	envTokenFile          = "SSH_BASTION_TOKEN_FILE"
	envKeyPullSeconds     = "SSH_BASTION_KEY_PULL_SECONDS"
	envKeyMaxStaleSeconds = "SSH_BASTION_KEY_MAX_STALE_SECONDS"
	envRecheckSeconds     = "SSH_BASTION_RECHECK_SECONDS"
	envRecheckMaxMissed   = "SSH_BASTION_RECHECK_MAX_MISSED"

	defaultListenAddr      = ":2222"
	defaultKeyPull         = 10 * time.Second
	defaultKeyMaxStale     = 2 * time.Minute
	defaultRecheck         = 30 * time.Second
	defaultRecheckMissed   = 3
	hostKeyFetchTimeout    = 15 * time.Second
	maxSettingSeconds      = 24 * 60 * 60
	maxSettingMissedChecks = 100
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, net.Listen); err != nil {
		fmt.Fprintln(os.Stderr, "sshbastion:", err)
		os.Exit(1)
	}
}

// settings is the bastion's configuration, read once at start.
type settings struct {
	listenAddr      string
	controlPlaneURL string
	token           func() (string, error)
	serviceCIDRs    []netip.Prefix
	keyPull         time.Duration
	keyMaxStale     time.Duration
	recheck         time.Duration
	recheckMissed   int
}

func run(ctx context.Context, getenv func(string) string, listen func(network, address string) (net.Listener, error)) error {
	cfg, err := loadSettings(getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	control, err := cpclient.New(cpclient.Config{BaseURL: cfg.controlPlaneURL, Token: cfg.token, Logger: logger})
	if err != nil {
		return fmt.Errorf("%s: %w", envControlPlaneURL, err)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, hostKeyFetchTimeout)
	hostKey, err := control.HostKey(fetchCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("host key: %w", err)
	}
	dialer, err := sshbastion.NewServiceDialer(sshbastion.ServiceDialerConfig{ServiceCIDRs: cfg.serviceCIDRs})
	if err != nil {
		return err
	}
	keys := cpclient.NewKeyCache(control, cpclient.KeyCacheConfig{MaxStale: cfg.keyMaxStale, Logger: logger})
	server, err := sshbastion.New(bastionConfig(cfg, hostKey, keys, control, dialer, logger))
	if err != nil {
		return err
	}
	ln, err := listen("tcp", cfg.listenAddr)
	if err != nil {
		return err
	}
	pullCtx, stopPulls := context.WithCancel(ctx)
	defer stopPulls()
	go keys.Run(pullCtx, cfg.keyPull)
	logger.Info("ssh bastion listening", "addr", cfg.listenAddr)
	return server.Serve(ctx, ln)
}

// bastionConfig is the server over the control plane: control answers
// opens, rechecks and reports; keys answers logins.
func bastionConfig(cfg settings, hostKey ssh.Signer, keys sshbastion.KeyDirectory, control *cpclient.Client,
	dialer sshbastion.Dialer, logger *slog.Logger) sshbastion.Config {
	return sshbastion.Config{HostKey: hostKey, Keys: keys, Authorizer: control, Dialer: dialer, Reports: control, Rechecker: control,
		RecheckInterval: cfg.recheck, RecheckMaxMissed: cfg.recheckMissed, Logger: logger}
}

func loadSettings(getenv func(string) string) (settings, error) {
	cfg := settings{listenAddr: getenv(envListenAddr), controlPlaneURL: strings.TrimSpace(getenv(envControlPlaneURL))}
	if cfg.listenAddr == "" {
		cfg.listenAddr = defaultListenAddr
	}
	token, err := tokenSource(getenv)
	if err != nil {
		return settings{}, err
	}
	cfg.token = token
	if cfg.serviceCIDRs, err = parseServiceCIDRs(getenv(envServiceCIDRs)); err != nil {
		return settings{}, err
	}
	if err := cfg.readTimings(getenv); err != nil {
		return settings{}, err
	}
	return cfg, nil
}

// tokenSource prefers the mounted file, read on every call so a rotated
// token is picked up.
func tokenSource(getenv func(string) string) (func() (string, error), error) {
	if file := getenv(envTokenFile); file != "" {
		return cpclient.FileToken(file), nil
	}
	literal := strings.TrimSpace(getenv(envToken))
	if literal == "" {
		return nil, fmt.Errorf("%s or %s is required", envTokenFile, envToken)
	}
	return func() (string, error) { return literal, nil }, nil
}

func (cfg *settings) readTimings(getenv func(string) string) error {
	var err error
	if cfg.keyPull, err = secondsSetting(getenv, envKeyPullSeconds, defaultKeyPull); err != nil {
		return err
	}
	if cfg.keyMaxStale, err = secondsSetting(getenv, envKeyMaxStaleSeconds, defaultKeyMaxStale); err != nil {
		return err
	}
	if cfg.recheck, err = secondsSetting(getenv, envRecheckSeconds, defaultRecheck); err != nil {
		return err
	}
	if cfg.recheckMissed, err = positiveSetting(getenv, envRecheckMaxMissed, defaultRecheckMissed, maxSettingMissedChecks); err != nil {
		return err
	}
	if cfg.keyMaxStale <= cfg.keyPull {
		return fmt.Errorf("%s must be longer than %s", envKeyMaxStaleSeconds, envKeyPullSeconds)
	}
	return nil
}

func secondsSetting(getenv func(string) string, name string, fallback time.Duration) (time.Duration, error) {
	seconds, err := positiveSetting(getenv, name, int(fallback/time.Second), maxSettingSeconds)
	return time.Duration(seconds) * time.Second, err
}

// positiveSetting reads a whole number from 1 to most, or fallback when unset.
func positiveSetting(getenv func(string) string, name string, fallback, most int) (int, error) {
	raw := strings.TrimSpace(getenv(name))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > most {
		return 0, fmt.Errorf("%s must be a whole number from 1 to %d", name, most)
	}
	return value, nil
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
		return nil, errors.New(envServiceCIDRs + " is not set")
	}
	return cidrs, nil
}
