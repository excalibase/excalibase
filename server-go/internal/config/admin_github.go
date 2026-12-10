package config

import (
	"errors"
	"os"
	"strings"
)

// AdminGitHubApp is the GitHub OAuth app of the admin host (EXC-987). GitHub allows
// one callback per app, so the Studio app cannot finish a sign-in there.
type AdminGitHubApp struct {
	ClientID     string
	ClientSecret string
}

func loadAdminGitHub() AdminGitHubApp {
	return AdminGitHubApp{
		ClientID:     strings.TrimSpace(os.Getenv("ADMIN_GITHUB_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(os.Getenv("ADMIN_GITHUB_CLIENT_SECRET")),
	}
}

// check refuses half an app, and an app with no admin host to serve.
func (a AdminGitHubApp) check(adminHost string) error {
	if (a.ClientID == "") != (a.ClientSecret == "") {
		return errors.New("ADMIN_GITHUB_CLIENT_ID and ADMIN_GITHUB_CLIENT_SECRET must be set together")
	}
	if a.ClientID != "" && adminHost == "" {
		return errors.New("ADMIN_GITHUB_CLIENT_ID needs ADMIN_HOST: there is no admin host to sign in on")
	}
	return nil
}
