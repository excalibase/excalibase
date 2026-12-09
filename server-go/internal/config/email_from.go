package config

// EmailFrom is the From identity one email provider sends as.
type EmailFrom struct {
	Address string
	Name    string
}

// loadEmailFrom resolves the From settings. Precedence, highest first:
// <PROVIDER>_FROM_ADDRESS/NAME, EMAIL_FROM_ADDRESS/NAME, EMAIL_FROM (address
// only), then the built-in default. The shared EmailFromAddress/Name, which
// operational mail passes explicitly, then take the active provider's identity.
func loadEmailFrom(cfg *AppConfig) {
	cfg.EmailFromAddress = envOr("EMAIL_FROM_ADDRESS", envOr("EMAIL_FROM", "noreply@excalibase.io"))
	cfg.EmailFromName = envOr("EMAIL_FROM_NAME", "Excalibase")
	provider := func(prefix string) EmailFrom {
		return EmailFrom{
			Address: envOr(prefix+"_FROM_ADDRESS", cfg.EmailFromAddress),
			Name:    envOr(prefix+"_FROM_NAME", cfg.EmailFromName),
		}
	}
	cfg.SESFrom = provider("SES")
	cfg.ResendFrom = provider("RESEND")
	cfg.SMTPFrom = provider("SMTP")
	if active, ok := cfg.activeEmailFrom(); ok {
		cfg.EmailFromAddress, cfg.EmailFromName = active.Address, active.Name
	}
}

// activeEmailFrom is the From of the provider buildEmailSender picks; none means SES.
func (cfg *AppConfig) activeEmailFrom() (EmailFrom, bool) {
	switch cfg.EmailProvider {
	case "", "ses":
		return cfg.SESFrom, true
	case "resend":
		return cfg.ResendFrom, true
	case "smtp":
		return cfg.SMTPFrom, true
	}
	return EmailFrom{}, false
}
