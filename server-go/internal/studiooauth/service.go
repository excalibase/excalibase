// Package studiooauth signs developers in to Studio with Google or GitHub:
// authorization code with PKCE, a state bound to the browser and spent once,
// and only a provider-verified email address accepted.
package studiooauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// stateTTL bounds how long a sign-in may sit at the provider.
const stateTTL = 10 * time.Minute

var (
	ErrUnknownProvider       = errors.New("unknown sign-in provider")
	ErrProviderNotConfigured = errors.New("sign-in provider is not configured")
	ErrStateInvalid          = errors.New("sign-in state is invalid or has expired")
	ErrEmailNotVerified      = errors.New("the provider has not verified this email address")
	// ErrSurfaceNotConfigured is a sign-in for a host that is not an allowed finish host.
	ErrSurfaceNotConfigured = errors.New("sign-in is not available on this host")
	// ErrAdminGitHubNotConfigured is GitHub sign-in on the admin host without its own OAuth app:
	// GitHub allows one callback per app, so the Studio app cannot serve it.
	ErrAdminGitHubNotConfigured = errors.New("GitHub sign-in on the admin host needs its own GitHub OAuth app")
)

// Surface is the host a sign-in finishes on. It is one of the two constants
// below, chosen by the server from the host the sign-in started on and kept in
// the stored state; nothing the browser sends names it.
type Surface string

const (
	SurfaceStudio Surface = "studio"
	SurfaceAdmin  Surface = "admin"
)

// Identity is a provider account with a provider-verified email.
type Identity struct {
	Provider string
	Subject  string
	Email    string
}

type secretReader interface {
	Get(path string) (map[string]string, error)
}

// StateStore keeps sign-in state server-side between start and callback.
type StateStore interface {
	SaveOAuthState(ctx context.Context, stateHash string, state domain.OAuthState, expiresAt time.Time) error
	// ConsumeOAuthState returns and deletes a live state; a missing or
	// expired one is ErrStateInvalid.
	ConsumeOAuthState(ctx context.Context, stateHash string, now time.Time) (*domain.OAuthState, error)
}

type Service struct {
	providers    map[string]Provider
	order        []string
	secrets      secretReader
	states       StateStore
	callbackBase string
	// adminBase and adminGitHub serve sign-in on the admin host (EXC-987); empty when it has none.
	adminBase   string
	adminGitHub oauthClient
	http        *http.Client
	now         func() time.Time
	// ActivityWindowDays is how far back public events count as activity (EXC-899).
	ActivityWindowDays int
}

type oauthClient struct{ id, secret string }

// ConfigureAdmin lets sign-in finish on the admin host. Google reuses the vault
// client with a second redirect URI; GitHub needs the admin host's own OAuth app.
// An empty base turns the admin host off again.
func (s *Service) ConfigureAdmin(base, githubClientID, githubClientSecret string) {
	s.adminBase = strings.TrimRight(base, "/")
	s.adminGitHub = oauthClient{id: githubClientID, secret: githubClientSecret}
}

// New builds the sign-in service. Client ids and secrets are read from the
// vault at oauth/studio/<provider> on each use, never from the browser.
func New(providers []Provider, secrets secretReader, states StateStore, callbackBase string, httpClient *http.Client) *Service {
	s := &Service{
		providers: map[string]Provider{}, secrets: secrets, states: states,
		callbackBase: strings.TrimRight(callbackBase, "/"), http: httpClient, now: time.Now,
	}
	for _, p := range providers {
		s.providers[p.Name] = p
		s.order = append(s.order, p.Name)
	}
	return s
}

// Configured lists the providers that can sign in on Studio's own host, in offer order.
func (s *Service) Configured() []string { return s.ConfiguredOn(SurfaceStudio) }

// ConfiguredOn lists the providers that can sign in on a surface, in offer order.
func (s *Service) ConfiguredOn(surface Surface) []string {
	if s == nil {
		return []string{}
	}
	names := []string{}
	for _, name := range s.order {
		if _, err := s.config(name, surface); err == nil {
			names = append(names, name)
		}
	}
	return names
}

// Start records a fresh state and PKCE verifier and returns the provider URL
// to send the browser to, and the state to bind to the browser.
func (s *Service) Start(ctx context.Context, provider, inviteHash string, surface Surface) (string, string, error) {
	cfg, err := s.config(provider, surface)
	if err != nil {
		return "", "", err
	}
	state, err := randomToken()
	if err != nil {
		return "", "", err
	}
	verifier := oauth2.GenerateVerifier()
	record := domain.OAuthState{Provider: provider, CodeVerifier: verifier, InviteHash: inviteHash, Surface: string(surface)}
	if err := s.states.SaveOAuthState(ctx, hashState(state), record, s.now().Add(stateTTL)); err != nil {
		return "", "", fmt.Errorf("save sign-in state: %w", err)
	}
	return cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), state, nil
}

// Finish checks the callback's state against the browser's, exchanges the
// code with the recorded verifier and returns the provider-verified identity
// plus the invite the sign-in started from and the surface it finishes on.
func (s *Service) Finish(ctx context.Context, provider, queryState, browserState, code string) (Identity, string, Surface, error) {
	if queryState == "" || subtle.ConstantTimeCompare([]byte(queryState), []byte(browserState)) != 1 {
		return Identity{}, "", "", ErrStateInvalid
	}
	record, err := s.states.ConsumeOAuthState(ctx, hashState(queryState), s.now())
	if err != nil {
		return Identity{}, "", "", ErrStateInvalid
	}
	if record.Provider != provider || record.Purpose != "" {
		return Identity{}, "", "", ErrStateInvalid
	}
	surface := Surface(record.Surface)
	if surface != SurfaceStudio && surface != SurfaceAdmin {
		return Identity{}, "", "", ErrStateInvalid
	}
	cfg, err := s.config(provider, surface)
	if err != nil {
		return Identity{}, "", "", err
	}
	token, err := cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, s.http), code, oauth2.VerifierOption(record.CodeVerifier))
	if err != nil {
		return Identity{}, "", "", fmt.Errorf("exchange the authorization code: %w", err)
	}
	p := s.providers[provider]
	identity, err := p.identify(ctx, s.http, p.Endpoints.APIBase, token.AccessToken)
	if err != nil {
		return Identity{}, "", "", err
	}
	return identity, record.InviteHash, surface, nil
}

func (s *Service) config(provider string, surface Surface) (*oauth2.Config, error) {
	p, ok := s.providers[provider]
	if !ok {
		return nil, ErrUnknownProvider
	}
	base, err := s.baseFor(surface)
	if err != nil {
		return nil, err
	}
	client, err := s.clientFor(provider, surface)
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{
		ClientID:     client.id,
		ClientSecret: client.secret,
		Endpoint:     oauth2.Endpoint{AuthURL: p.Endpoints.AuthURL, TokenURL: p.Endpoints.TokenURL},
		RedirectURL:  CallbackURL(base, provider),
		Scopes:       p.Scopes,
	}, nil
}

func (s *Service) baseFor(surface Surface) (string, error) {
	switch {
	case surface == SurfaceStudio:
		return s.callbackBase, nil
	case surface == SurfaceAdmin && s.adminBase != "":
		return s.adminBase, nil
	default:
		return "", ErrSurfaceNotConfigured
	}
}

// clientFor is the OAuth client a provider uses on a surface: the vault's, except GitHub on the admin host.
func (s *Service) clientFor(provider string, surface Surface) (oauthClient, error) {
	if surface == SurfaceAdmin && provider == githubProvider {
		if !s.enabledInVault(provider) {
			return oauthClient{}, ErrProviderNotConfigured
		}
		if s.adminGitHub.id == "" || s.adminGitHub.secret == "" {
			return oauthClient{}, ErrAdminGitHubNotConfigured
		}
		return s.adminGitHub, nil
	}
	if s.secrets == nil {
		return oauthClient{}, ErrProviderNotConfigured
	}
	creds, err := s.secrets.Get(SecretPath(provider))
	if err != nil || creds[FieldEnabled] != "true" || creds[FieldClientID] == "" || creds[FieldClientSecret] == "" {
		return oauthClient{}, ErrProviderNotConfigured
	}
	return oauthClient{id: creds[FieldClientID], secret: creds[FieldClientSecret]}, nil
}

// enabledInVault is the platform admins' on/off switch for a provider, which holds on every surface.
func (s *Service) enabledInVault(provider string) bool {
	if s.secrets == nil {
		return false
	}
	creds, err := s.secrets.Get(SecretPath(provider))
	return err == nil && creds[FieldEnabled] == "true"
}

// Vault layout of a provider's settings, read on every sign-in so a change
// applies without a restart.
const (
	FieldEnabled      = "enabled"
	FieldClientID     = "client_id"
	FieldClientSecret = "client_secret"
)

// SecretPath is where a provider's settings live in the vault.
func SecretPath(provider string) string {
	return "oauth/studio/" + provider
}

// CallbackURL is the redirect URI to register at the provider.
func CallbackURL(studioURL, provider string) string {
	return strings.TrimRight(studioURL, "/") + "/api/auth/oauth/" + provider + "/callback"
}

// Names lists the providers in offer order.
func (s *Service) Names() []string {
	return append([]string(nil), s.order...)
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("sign-in state: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func hashState(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}
