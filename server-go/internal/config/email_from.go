package config

// EmailFrom is the From identity one email provider sends as.
type EmailFrom struct {
	Address string
	Name    string
}

// loadEmailFrom resolves the From settings. Precedence, highest first:
// <PROVIDER>_FROM_ADDRESS/NAME, EMAIL_FROM_ADDRESS/NAME, EMAIL_FROM (address
// only), then the built-in default. The shared EmailFromAddress/Name carry
// the EMAIL_FROM_* level so every reader sees the same value.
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
}
