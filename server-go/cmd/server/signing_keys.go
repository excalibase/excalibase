package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	// signingKeyPublishWindow is how long a staged key is published before it may sign: longer than
	// every verifier's cache (auth reload 60 s, functions 30 s, engine 30 s, CDN 30 s) with room to spare.
	signingKeyPublishWindow = 30 * time.Minute
	// jwksSamples is how many times the auth service is asked for its key set; a Service spreads the
	// asks over its pods, so a pod still on the old version is likely to answer one of them.
	jwksSamples = 6
)

// newAdminSigningKeysHandler serves the rotation routes, or is nil when the vault cannot write
// compare-and-set (a remote vault client): rotation then stays off, never unsafe.
func newAdminSigningKeysHandler(cfg config.AppConfig, vc vaultclient.VaultClient) *handler.AdminSigningKeysHandler {
	ringVault, ok := vc.(vault.RingVault)
	if !ok {
		log.Println("signing key rotation: the vault client cannot do compare-and-set writes; /api/admin/signing-key is not mounted")
		return nil
	}
	keys := vault.NewSigningKeys(ringVault, vault.SigningKeyPolicy{AccessTTL: cfg.SigningKeyAccessTTL, PublishWindow: signingKeyPublishWindow}, time.Now)
	return handler.NewAdminSigningKeysHandler(keys, authServesKey(cfg.AuthInternalURL, &http.Client{Timeout: 5 * time.Second}))
}

// authServesKey fails closed: with no auth URL, or any sampled answer missing the key id, the key is not served.
func authServesKey(authURL string, client *http.Client) func(ctx context.Context, kid string) error {
	return func(ctx context.Context, kid string) error {
		if authURL == "" {
			return errors.New("AUTH_INTERNAL_URL is not set")
		}
		for range jwksSamples {
			if err := jwksHasKid(ctx, client, authURL+"/.well-known/jwks.json", kid); err != nil {
				return err
			}
		}
		return nil
	}
}

func jwksHasKid(ctx context.Context, client *http.Client, url, kid string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch jwks: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks answered %d", resp.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kid string `json:"kid"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&set); err != nil {
		return fmt.Errorf("decode jwks: %w", err)
	}
	for _, key := range set.Keys {
		if key.Kid == kid {
			return nil
		}
	}
	return fmt.Errorf("jwks does not list %s", kid)
}
