package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"slices"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	// signingKeyPublishWindow is how long a staged key is published before it may sign: longer than
	// every verifier's cache (auth reload 60 s, functions 30 s, engine 30 s, CDN 30 s) with room to spare.
	signingKeyPublishWindow = 30 * time.Minute
)

// auditLogger is the admin audit store the rotation routes write to.
type auditLogger interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// newAdminSigningKeysHandler serves the rotation routes, or is nil when the vault cannot write
// compare-and-set (a remote vault client): rotation then stays off, never unsafe.
func newAdminSigningKeysHandler(cfg config.AppConfig, vc vaultclient.VaultClient, audit auditLogger) *handler.AdminSigningKeysHandler {
	ringVault, ok := vc.(vault.RingVault)
	if !ok {
		log.Println("signing key rotation: the vault client cannot do compare-and-set writes; /api/admin/signing-key is not mounted")
		return nil
	}
	keys := vault.NewSigningKeys(ringVault, vault.SigningKeyPolicy{AccessTTL: cfg.SigningKeyAccessTTL, PublishWindow: signingKeyPublishWindow}, time.Now)
	client := &http.Client{Timeout: 5 * time.Second}
	return handler.NewAdminSigningKeysHandler(keys, authServesKey(cfg.AuthInternalURL, client, lookupHostAddrs), audit).
		WithAuthPods(authPodKeys(cfg.AuthInternalURL, client, lookupHostAddrs))
}

// podResolver lists the addresses behind a host. Pointed at a headless Service it answers with every pod.
type podResolver func(ctx context.Context, host string) ([]string, error)

func lookupHostAddrs(ctx context.Context, host string) ([]string, error) {
	return net.DefaultResolver.LookupHost(ctx, host)
}

// authServesKey fails closed: with no auth URL, no resolvable pod, or any single pod not listing the key id,
// the key is not served. Each pod is asked on its own address, never one connection many times.
func authServesKey(authURL string, client *http.Client, resolve podResolver) func(ctx context.Context, kid string) error {
	return func(ctx context.Context, kid string) error {
		if authURL == "" {
			return errors.New("AUTH_INTERNAL_URL is not set")
		}
		urls, err := podJWKSURLs(ctx, authURL, resolve)
		if err != nil {
			return err
		}
		for _, url := range urls {
			kids, err := fetchKids(ctx, client, url)
			if err != nil {
				return fmt.Errorf("pod %s: %w", url, err)
			}
			if !slices.Contains(kids, kid) {
				return fmt.Errorf("pod %s does not list %s", url, kid)
			}
		}
		return nil
	}
}

// authPodKeys asks every auth pod which key ids it serves, for the status page.
func authPodKeys(authURL string, client *http.Client, resolve podResolver) func(ctx context.Context) []handler.AuthPodKeys {
	return func(ctx context.Context) []handler.AuthPodKeys {
		urls, err := podJWKSURLs(ctx, authURL, resolve)
		if err != nil {
			log.Printf("WARN: signing key: list the auth pods: %v", err)
			return []handler.AuthPodKeys{{Pod: "auth", Error: podProblem(err)}}
		}
		out := make([]handler.AuthPodKeys, 0, len(urls))
		for _, url := range urls {
			pod := handler.AuthPodKeys{Pod: podOf(url)}
			if kids, err := fetchKids(ctx, client, url); err != nil {
				log.Printf("WARN: signing key: ask auth pod %s for its keys: %v", pod.Pod, err)
				pod.Error = podProblem(err)
			} else {
				pod.Kids = kids
			}
			out = append(out, pod)
		}
		return out
	}
}

// Phrases the status shows for a pod that could not be asked. The full error, which names hosts, addresses and
// URLs, goes to the log only.
// causeFormat wraps a typed error around the underlying cause.
const causeFormat = "%w: %v"

const (
	podUnreachable = "unreachable"
	podUnreadable  = "key set unreadable"
	podNoAddress   = "auth address is not configured"
)

var (
	errAuthURL        = errors.New("AUTH_INTERNAL_URL is not a URL")
	errJWKSUnreadable = errors.New("the key set could not be decoded")
)

// jwksStatusError is a pod that answered the key set request with something but 200.
type jwksStatusError struct{ code int }

func (e jwksStatusError) Error() string { return fmt.Sprintf("jwks answered %d", e.code) }

// podProblem is the short phrase for err, with nothing of the network in it.
func podProblem(err error) string {
	var status jwksStatusError
	switch {
	case errors.As(err, &status):
		return fmt.Sprintf("answered %d", status.code)
	case errors.Is(err, errJWKSUnreadable):
		return podUnreadable
	case errors.Is(err, errAuthURL):
		return podNoAddress
	default:
		return podUnreachable
	}
}

// podJWKSURLs is one JWKS URL per address the auth host resolves to, in a stable order.
func podJWKSURLs(ctx context.Context, authURL string, resolve podResolver) ([]string, error) {
	parsed, err := neturl.Parse(authURL)
	if err != nil || parsed.Hostname() == "" {
		return nil, fmt.Errorf("%w: %q", errAuthURL, authURL)
	}
	addrs, err := resolve(ctx, parsed.Hostname())
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", parsed.Hostname(), err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("%s resolves to no auth pod", parsed.Hostname())
	}
	slices.Sort(addrs)
	urls := make([]string, 0, len(addrs))
	for _, addr := range addrs {
		host := addr
		if port := parsed.Port(); port != "" {
			host = net.JoinHostPort(addr, port)
		} else if strings.Contains(addr, ":") {
			host = "[" + addr + "]"
		}
		urls = append(urls, parsed.Scheme+"://"+host+"/.well-known/jwks.json")
	}
	return urls, nil
}

func podOf(jwksURL string) string {
	parsed, err := neturl.Parse(jwksURL)
	if err != nil {
		return jwksURL
	}
	return parsed.Host
}

// fetchKids reads the key ids one pod publishes, on a connection of its own.
func fetchKids(ctx context.Context, client *http.Client, url string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Close = true
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch jwks: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, jwksStatusError{code: resp.StatusCode}
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&set); err != nil {
		return nil, fmt.Errorf(causeFormat, errJWKSUnreadable, err)
	}
	kids := make([]string, 0, len(set.Keys))
	for _, key := range set.Keys {
		kids = append(kids, key.Kid)
	}
	return kids, nil
}
