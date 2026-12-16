package domain

// ProjectInfo is a flat combined view of a project + its owning org.
// Returned by GET /api/projects/{projectId}/info so callers (notably
// the auth service at JWT-mint time) can embed display names for support
// dashboards/log search without round-tripping multiple endpoints.
type ProjectInfo struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	OrgID       string `json:"orgId"`
	OrgSlug     string `json:"orgSlug"`
	OrgName     string `json:"orgName"`
	// RealtimeAutoEnable controls whether NoSQL auto-create adds new
	// collection tables to the cdc_watcher publication. v1 defaults to
	// true; future: per-project override stored on instances row.
	RealtimeAutoEnable bool `json:"realtimeAutoEnable"`
	// CorsAllowedOrigins is the project's browser-origin allowlist (EXC-23):
	// canonical absolute origins, or the single "*" entry. Empty means the
	// data plane sends no CORS headers for the project. Never null.
	CorsAllowedOrigins []string `json:"corsAllowedOrigins"`
	// RequireEmailVerification and SiteURL are the project's auth settings
	// (EXC-367): whether the auth service must verify a new signup's email
	// before it can log in, and the site URL used to build redirect/callback
	// links. No row = the zero value (verification off, no site URL). Never
	// null.
	RequireEmailVerification bool   `json:"requireEmailVerification"`
	SiteURL                  string `json:"siteUrl"`
	// AllowNewUsers is whether sign-up is open; always sent, whatever the
	// sign-in setting (EXC-457), so a project can close registration on any deploy.
	AllowNewUsers bool `json:"allowNewUsers"`
	// ProjectOAuthInfo carries the sign-in keys (EXC-662); nil keeps them off the wire.
	*ProjectOAuthInfo
	// UserAPIEnabled is sent as true; nil keeps the key off the wire.
	UserAPIEnabled *bool `json:"userApiEnabled,omitempty"`
	// StableSubject is sent as true. It tells the auth service to add the
	// is_guest claim; sub is the account id either way.
	StableSubject *bool `json:"stableSubject,omitempty"`
	// MFAEnabled is sent, as true, only when the project switched MFA on; the key is in the vault, never here.
	MFAEnabled *bool `json:"mfaEnabled,omitempty"`
	// MFAKeyFingerprint is the SHA-256 of that key, sent with MFAEnabled.
	MFAKeyFingerprint string `json:"mfaKeyFingerprint,omitempty"`
	// AuthHooks is sent only while the authhooks flag is on, then always
	// (possibly {}); nil keeps the key off the wire.
	AuthHooks *AuthHooksInfo `json:"authHooks,omitempty"`
}

// AuthHooksInfo is the URL of each enabled auth hook (EXC-662); a hook that
// is off has no key.
type AuthHooksInfo struct {
	CustomAccessToken string `json:"customAccessToken,omitempty"`
	BeforeUserCreated string `json:"beforeUserCreated,omitempty"`
	SendEmail         string `json:"sendEmail,omitempty"`
}

// Set records the URL of one enabled hook; an unknown hook is ignored.
func (i *AuthHooksInfo) Set(hook, url string) {
	switch hook {
	case AuthHookCustomAccessToken:
		i.CustomAccessToken = url
	case AuthHookBeforeUserCreated:
		i.BeforeUserCreated = url
	case AuthHookSendEmail:
		i.SendEmail = url
	}
}

// ProjectOAuthInfo is the end-user OAuth policy the auth service enforces:
// where it may redirect, whether sign-up is open, and the providers it may
// offer. Never null inside.
type ProjectOAuthInfo struct {
	RedirectURLs   []string            `json:"redirectUrls"`
	OAuthProviders []OAuthProviderInfo `json:"oauthProviders"`
	// EmailOTPEnabled is sent as true.
	EmailOTPEnabled *bool `json:"emailOtpEnabled,omitempty"`
	// GuestSignInEnabled is sent as true; the captcha key
	// only when the project also has a Turnstile secret.
	GuestSignInEnabled  *bool `json:"guestSignInEnabled,omitempty"`
	GuestCaptchaEnabled bool  `json:"guestCaptchaEnabled,omitempty"`
}
