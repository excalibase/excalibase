package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/endusers"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/studiooauth"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// wireProjectCors attaches the per-project browser-origin allowlist store
// (EXC-23). It lives in the platform Postgres; without it the /cors API is
// unavailable and /info reports no origins, so the data plane sends no CORS
// headers rather than guessing.
func wireProjectCors(sqlStore storage.PlatformStore, provHandler *handler.ProvisioningHandler) {
	if corsStore, ok := sqlStore.(storage.ProjectCorsStore); ok {
		provHandler.SetCorsStore(corsStore)
		return
	}
	log.Println("WARN: no Postgres platform store — the per-project CORS allowlist API is unavailable")
}

// wireProjectAuthSettings attaches the per-project auth settings store
// (EXC-367). It lives in the platform Postgres; without it the
// /auth-settings API is unavailable and /info reports the zero value
// (verification off, no site URL) rather than guessing.
func wireProjectAuthSettings(sqlStore storage.PlatformStore, provHandler *handler.ProvisioningHandler) {
	if authStore, ok := sqlStore.(storage.ProjectAuthSettingsStore); ok {
		provHandler.SetAuthSettingsStore(authStore)
		return
	}
	log.Println("WARN: no Postgres platform store — the per-project auth settings API is unavailable")
}

// wireAuthOAuth attaches end-user sign-in (EXC-662). Everything it adds to
// /info and /auth-settings stays off the wire while authoauth and authotp are off.
func wireAuthOAuth(cfg config.AppConfig, sqlStore storage.PlatformStore, vc vaultclient.VaultClient, provHandler *handler.ProvisioningHandler) {
	deps := handler.AuthOAuthDeps{Flags: cfg.Features(), PublicBaseURL: cfg.PublicBaseURL, Audit: sqlStore}
	deps.Providers, _ = sqlStore.(storage.ProjectAuthProviderStore)
	deps.SignIn, _ = sqlStore.(storage.ProjectAuthSignInStore)
	deps.Hooks, _ = sqlStore.(storage.ProjectAuthHookStore)
	deps.MFA, _ = sqlStore.(storage.ProjectAuthMFAStore)
	if vc != nil {
		deps.Secrets = vc
	}
	provHandler.SetAuthOAuth(deps)
}

// newSignupGuard refuses throwaway mail and floods of sign-ups from one network (EXC-755).
// newStudioAuthHandlers builds Studio sign-in and its second step, which need each other.
func newStudioAuthHandlers(cfg config.AppConfig, store storage.InstanceStore, sqlStore storage.PlatformStore, vc vaultclient.VaultClient,
	rateCounter ratelimit.Counter, emailVerifier *handler.EmailVerifier) (*handler.AuthHandler, *handler.StudioMFAHandler) {
	authHandler := handler.NewAuthHandler(sqlStore, sqlStore)
	authHandler.SetAccountFailureCap(cfg.LoginAccountFailureCap)
	authHandler.SetOrgStore(sqlStore)
	authHandler.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
	authHandler.SetAuditLog(sqlStore)
	authHandler.SetDeletionQueue(accountdelete.NewPostgresStore(sqlStore.DB()))
	studioMFAHandler := handler.NewStudioMFAHandler(sqlStore, vc, authHandler)
	authHandler.SetStudioMFA(studioMFAHandler)
	authHandler.SetRateCounter(rateCounter)
	authHandler.SetSignupGuard(newSignupGuard(cfg, rateCounter))
	authHandler.SetInstanceStore(store)
	authHandler.SetInviteOnly(cfg.RegistrationMode == "invite")
	authHandler.SetSetupTokenStore(sqlStore)
	authHandler.SetEmailVerifier(emailVerifier)
	return authHandler, studioMFAHandler
}

func newSignupGuard(cfg config.AppConfig, counter ratelimit.Counter) *abuse.SignupGuard {
	return abuse.NewSignupGuard(abuse.NewEmailPolicy(nil), counter, cfg.SignupsPerHour)
}

// buildStudioOAuthHandlers offers Google and GitHub sign-in for the providers
// whose client id and secret are in the vault at oauth/studio/<provider>, and,
// beside it, builds the GitHub verification of the limited trial (EXC-899). Both use the one GitHub
// callback, so the sign-in handler hands verification callbacks over.
func buildStudioOAuthHandlers(cfg config.AppConfig, vc vaultclient.VaultClient, sqlStore storage.PlatformStore, authHandler *handler.AuthHandler, mail email.Sender) (*handler.StudioOAuthHandler, *handler.TrustVerifyHandler) {
	signIn := studiooauth.New(studioSignInProviders(), vc, sqlStore, cfg.StudioURL, &http.Client{Timeout: 15 * time.Second})
	signIn.ActivityWindowDays = cfg.Trust.GitHubActivityWindowDays
	configureAdminSignIn(cfg, signIn)
	oauth := handler.NewStudioOAuthHandler(signIn, authHandler, sqlStore, cfg.StudioURL)
	oauth.SetAdminHost(cfg.AdminHost)
	oauth.SetLinkedSignInMail(handler.NewStudioAccountMailer(mail, cfg.StudioURL, cfg.EmailProductName), cfg.SupportEmail)
	holder, ok := sqlStore.(interface {
		Verifications(cooldownDays int) trust.VerificationStore
	})
	if !ok {
		return oauth, nil
	}
	verifications := holder.Verifications(cfg.Trust.ClaimCooldownDays)
	wait := time.Duration(cfg.Trust.VerifyRetryMinutes) * time.Minute
	verifier := trust.NewVerifier(cfg.Features(), signIn, verifications, trustPolicy(cfg), wait)
	verify := handler.NewTrustVerifyHandler(verifier, signIn, verifications, trustPolicy(cfg), wait, cfg.StudioURL)
	oauth.SetVerifyCallback(verify.Callback)
	return oauth, verify
}

// configureAdminSignIn lets provider sign-in finish on the admin host (EXC-987). With no ADMIN_HOST it stays off.
func configureAdminSignIn(cfg config.AppConfig, signIn *studiooauth.Service) {
	signIn.ConfigureAdmin(cfg.AdminOrigin(), cfg.AdminGitHub.ClientID, cfg.AdminGitHub.ClientSecret)
}

func studioSignInProviders() []studiooauth.Provider {
	return []studiooauth.Provider{studiooauth.Google(studiooauth.GoogleEndpoints), studiooauth.GitHub(studiooauth.GitHubEndpoints)}
}

// buildSSOProvidersHandler lets platform admins configure the providers in the
// vault path sign-in reads on every request.
func buildSSOProvidersHandler(cfg config.AppConfig, vc vaultclient.VaultClient, audit storage.PlatformStore) *handler.SSOProvidersHandler {
	names := make([]string, 0, 2)
	for _, p := range studioSignInProviders() {
		names = append(names, p.Name)
	}
	if vc == nil {
		return handler.NewSSOProvidersHandler(names, nil, cfg.StudioURL, audit)
	}
	return handler.NewSSOProvidersHandler(names, vc, cfg.StudioURL, audit)
}

// buildSDKKeyManager reaches excalibase-auth with a key-admin token signed by
// the platform key in vault. Without an auth URL or a vault the SDK key
// routes answer 503.
func buildSDKKeyManager(cfg config.AppConfig, vc vaultclient.VaultClient) handler.SDKKeyManager {
	if cfg.AuthInternalURL == "" || vc == nil {
		log.Println("WARN: AUTH_INTERNAL_URL or vault not set — SDK key management is unavailable")
		return nil
	}
	return sdkkeys.NewClient(cfg.AuthInternalURL, sdkkeys.NewSigner(vc), &http.Client{Timeout: 15 * time.Second})
}

// buildEndUserManager reaches excalibase-auth with a user-admin token naming
// the Studio user. Without an auth URL or a vault the end-user routes answer 503.
func buildEndUserManager(cfg config.AppConfig, vc vaultclient.VaultClient) handler.EndUserManager {
	if cfg.AuthInternalURL == "" || vc == nil {
		log.Println("WARN: AUTH_INTERNAL_URL or vault not set — end-user role management is unavailable")
		return nil
	}
	return endusers.NewClient(cfg.AuthInternalURL, sdkkeys.NewSigner(vc), &http.Client{Timeout: 15 * time.Second})
}

// setUpFirstAdminToken fails the start when the one-time first-admin token
// cannot be set up; see establishFirstAdminSetupToken.
func setUpFirstAdminToken(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	err := establishFirstAdminSetupToken(context.Background(), cfg, sqlStore, os.Getenv("SETUP_TOKEN"), log.Printf)
	if err != nil {
		log.Fatalf("Failed to bootstrap first-admin setup token: %v", err)
	}
}

// adoptBootstrapServiceToken gives svc-bootstrap the token the chart generated
// into a Secret (BOOTSTRAP_SERVICE_TOKEN), so the bootstrap Job and the
// token-rotation CronJob never need the platform admin's password (EXC-485).
func adoptBootstrapServiceToken(cfg config.AppConfig, sqlStore storage.PlatformStore) {
	err := auth.AdoptBootstrapServiceToken(context.Background(), sqlStore, sqlStore,
		os.Getenv("BOOTSTRAP_SERVICE_TOKEN"), cfg.BootstrapServicePermissions)
	if err != nil {
		log.Fatalf("Failed to adopt the bootstrap service token: %v", err)
	}
}
