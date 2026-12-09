package config

import "testing"

var emailFromVars = []string{
	"EMAIL_PROVIDER", "EMAIL_FROM", "EMAIL_FROM_ADDRESS", "EMAIL_FROM_NAME",
	"SES_FROM_ADDRESS", "SES_FROM_NAME",
	"RESEND_FROM_ADDRESS", "RESEND_FROM_NAME",
	"SMTP_FROM_ADDRESS", "SMTP_FROM_NAME",
}

func clearEmailFrom(t *testing.T) {
	t.Helper()
	for _, k := range emailFromVars {
		t.Setenv(k, "")
	}
}

func TestEmailFromDefaultsReachEveryProvider(t *testing.T) {
	clearEmailFrom(t)
	cfg := Load()
	for name, got := range map[string]string{
		"ses": cfg.SESFrom.Address, "resend": cfg.ResendFrom.Address, "smtp": cfg.SMTPFrom.Address,
	} {
		if got != "noreply@excalibase.io" {
			t.Errorf("%s from address: got %q", name, got)
		}
	}
	for name, got := range map[string]string{
		"ses": cfg.SESFrom.Name, "resend": cfg.ResendFrom.Name, "smtp": cfg.SMTPFrom.Name,
	} {
		if got != "Excalibase" {
			t.Errorf("%s from name: got %q", name, got)
		}
	}
}

func TestEmailFromAddressOverridesEmailFrom(t *testing.T) {
	clearEmailFrom(t)
	t.Setenv("EMAIL_FROM", "legacy@corp")
	t.Setenv("EMAIL_FROM_ADDRESS", "ops@corp")
	cfg := Load()
	if cfg.EmailFromAddress != "ops@corp" || cfg.SESFrom.Address != "ops@corp" ||
		cfg.ResendFrom.Address != "ops@corp" || cfg.SMTPFrom.Address != "ops@corp" {
		t.Errorf("EMAIL_FROM_ADDRESS must win over EMAIL_FROM: %+v", cfg.EmailFromAddress)
	}
}

func TestEmailFromLegacyNameStillWorks(t *testing.T) {
	clearEmailFrom(t)
	t.Setenv("EMAIL_FROM", "legacy@corp")
	t.Setenv("EMAIL_FROM_NAME", "Corp")
	cfg := Load()
	if cfg.SESFrom.Address != "legacy@corp" || cfg.SESFrom.Name != "Corp" {
		t.Errorf("got %q %q", cfg.SESFrom.Address, cfg.SESFrom.Name)
	}
}

func TestProviderFromWinsOverEmailFrom(t *testing.T) {
	clearEmailFrom(t)
	t.Setenv("EMAIL_FROM_ADDRESS", "ops@corp")
	t.Setenv("EMAIL_FROM_NAME", "Ops")
	t.Setenv("SES_FROM_ADDRESS", "ses@corp")
	t.Setenv("SES_FROM_NAME", "SES")
	t.Setenv("RESEND_FROM_ADDRESS", "resend@corp")
	t.Setenv("RESEND_FROM_NAME", "Resend")
	t.Setenv("SMTP_FROM_ADDRESS", "smtp@corp")
	t.Setenv("SMTP_FROM_NAME", "SMTP")
	cfg := Load()
	cases := []struct{ name, gotA, wantA, gotN, wantN string }{
		{"ses", cfg.SESFrom.Address, "ses@corp", cfg.SESFrom.Name, "SES"},
		{"resend", cfg.ResendFrom.Address, "resend@corp", cfg.ResendFrom.Name, "Resend"},
		{"smtp", cfg.SMTPFrom.Address, "smtp@corp", cfg.SMTPFrom.Name, "SMTP"},
	}
	for _, c := range cases {
		if c.gotA != c.wantA || c.gotN != c.wantN {
			t.Errorf("%s: got %q %q", c.name, c.gotA, c.gotN)
		}
	}
	// No EMAIL_PROVIDER means SES, so operational mail sends as the SES identity.
	if cfg.EmailFromAddress != "ses@corp" || cfg.EmailFromName != "SES" {
		t.Errorf("shared from must be the active provider's: %q %q", cfg.EmailFromAddress, cfg.EmailFromName)
	}
}

// Operational mail passes cfg.EmailFrom* explicitly, so it must send as the
// identity the active provider is verified for.
func TestSharedFromFollowsTheActiveProvider(t *testing.T) {
	for _, tc := range []struct{ provider, want string }{
		{"", "ses@corp"}, {"ses", "ses@corp"}, {"resend", "resend@corp"}, {"smtp", "smtp@corp"}, {"noop", "ops@corp"},
	} {
		clearEmailFrom(t)
		t.Setenv("EMAIL_PROVIDER", tc.provider)
		t.Setenv("EMAIL_FROM_ADDRESS", "ops@corp")
		t.Setenv("SES_FROM_ADDRESS", "ses@corp")
		t.Setenv("RESEND_FROM_ADDRESS", "resend@corp")
		t.Setenv("SMTP_FROM_ADDRESS", "smtp@corp")
		if got := Load().EmailFromAddress; got != tc.want {
			t.Errorf("EMAIL_PROVIDER=%q: shared from = %q, want %q", tc.provider, got, tc.want)
		}
	}
}
