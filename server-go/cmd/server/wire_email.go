package main

import (
	"log"
	"os"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// newInternalEmailHandler wires the relay; sign-in mails need the platform
// store's project names and daily budget, so a store without them refuses
// sign-in mail. A reached daily limit is raised as an alert.
func newInternalEmailHandler(sender email.Sender, flags features.Flags, platform storage.PlatformStore, alerts *service.AlertingService, notifier service.AlertNotifier) *handler.InternalEmailHandler {
	relay := handler.NewInternalEmailHandler(sender)
	if source, ok := platform.(handler.SignInMailSource); ok {
		relay.WithSignInMail(flags, source)
	}
	if alerts != nil {
		relay.WithMailAlerts(service.NewMailLimitAlerts(alerts, notifier))
	}
	return relay
}

// mountEmailRoutes mounts /api/email (verify + reset flows) plus the
// /internal/email/send relay used by excalibase-auth.
func mountEmailRoutes(r *chi.Mux, d *handlerDeps) {
	r.Route("/api/email", func(r chi.Router) {
		// The send is keyed per user, not per project: it mails the caller's
		// own address and names no project to key on.
		d.emailTokensHandler.Routes(r, d.rlMailSend)
	})
	if d.internalEmail == nil {
		return
	}
	// The relay is a service-only route on the internal listener: RequireAuth
	// answers 401 without a valid token, and RequireCapability refuses
	// everything that is not a service token granting email:send — a studio
	// session or an ordinary PAT included, since neither carries a permission list.
	r.Group(func(r chi.Router) {
		r.Use(custommw.RequireInternalListener)
		r.Use(auth.RequireAuth)
		r.Use(custommw.RequireCapability(custommw.EmailRelayCapability()))
		d.internalEmail.Routes(r)
	})
}

// buildEmailSender picks the email provider from EMAIL_PROVIDER env.
// Supported values: "ses" (default — back-compat), "resend", "smtp", "noop".
// Falls back to noop on unrecognised values or missing creds so the
// platform still boots and email-dependent handlers return 503.
//
// SES creds: SES_ACCESS_KEY_ID + SES_SECRET_ACCESS_KEY (k8s secret ses-creds)
// Resend creds: RESEND_API_KEY (k8s secret resend-creds, or env directly)
// SMTP: SMTP_HOST [+ SMTP_PORT, SMTP_TLS, SMTP_USERNAME, SMTP_PASSWORD, SMTP_CA_FILE]
// Common: EMAIL_FROM_ADDRESS / EMAIL_FROM_NAME (or legacy SES_FROM_*)
func buildEmailSender(cfg config.AppConfig) email.Sender {
	provider := cfg.EmailProvider
	if provider == "" {
		provider = "ses" // back-compat default when the operator named none
	}
	switch provider {
	case "noop":
		log.Printf("INFO: EMAIL_PROVIDER=noop, email features will return 503")
		return email.NewNoopSender()
	case "resend":
		return buildResendSender(cfg)
	case "smtp":
		sender, err := buildSMTPSender(cfg)
		if err != nil {
			log.Fatalf("email: %v", err)
		}
		return sender
	case "ses":
		return buildSESSender(cfg)
	default:
		log.Printf("WARN: unknown EMAIL_PROVIDER=%q, falling back to noop", provider)
		return email.NewNoopSender()
	}
}

func buildSESSender(cfg config.AppConfig) email.Sender {
	keyID := cfg.SESAccessKeyID
	secret := cfg.SESSecretAccessKey
	region := cfg.SESRegion
	if keyID == "" || secret == "" {
		log.Printf("INFO: SES not configured, email features will return 503")
		return email.NewNoopSender()
	}
	if region == "" {
		region = "us-east-1"
	}
	from, fromName := cfg.SESFrom.Address, cfg.SESFrom.Name
	sender, err := email.NewSESSender(email.SESConfig{
		AccessKeyID:      keyID,
		SecretAccessKey:  secret,
		Region:           region,
		DefaultFrom:      from,
		DefaultFromName:  fromName,
		ConfigurationSet: cfg.SESConfigurationSet,
		SendsPerSecond:   14,
	})
	if err != nil {
		log.Printf("WARN: SES sender init failed (%v); falling back to noop", err)
		return email.NewNoopSender()
	}
	log.Printf("INFO: SES sender configured (region=%s from=%s)", region, from)
	return sender
}

func buildResendSender(cfg config.AppConfig) email.Sender {
	apiKey := cfg.ResendAPIKey
	if apiKey == "" {
		log.Printf("INFO: RESEND_API_KEY not set, email features will return 503")
		return email.NewNoopSender()
	}
	from, fromName := cfg.ResendFrom.Address, cfg.ResendFrom.Name
	rate := 2 // free tier; production tier raises via RESEND_RATE_PER_SEC
	if v := os.Getenv("RESEND_RATE_PER_SEC"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			rate = n
		}
	}
	sender, err := email.NewResendSender(email.ResendConfig{
		APIKey:          apiKey,
		DefaultFrom:     from,
		DefaultFromName: fromName,
		SendsPerSecond:  rate,
	})
	if err != nil {
		log.Printf("WARN: Resend sender init failed (%v); falling back to noop", err)
		return email.NewNoopSender()
	}
	log.Printf("INFO: Resend sender configured (from=%s rate=%d/s)", from, rate)
	return sender
}
