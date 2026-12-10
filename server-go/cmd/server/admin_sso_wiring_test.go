package main

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/studiooauth"
)

type githubEnabledVault struct{}

func (githubEnabledVault) Get(string) (map[string]string, error) {
	return map[string]string{studiooauth.FieldEnabled: "true"}, nil
}

func TestConfigureAdminSignIn(t *testing.T) {
	cases := map[string]struct {
		cfg  config.AppConfig
		want []string
	}{
		"no admin host":                 {config.AppConfig{}, []string{}},
		"admin host without GitHub app": {config.AppConfig{AdminHost: "admin.example.test"}, []string{}},
		"admin host with its GitHub app": {config.AppConfig{
			AdminHost: "admin.example.test", AdminGitHub: config.AdminGitHubApp{ClientID: "id", ClientSecret: "secret"},
		}, []string{"github"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			signIn := studiooauth.New(studioSignInProviders(), githubEnabledVault{}, nil, "https://studio.example.test", nil)
			configureAdminSignIn(tc.cfg, signIn)
			if got := signIn.ConfiguredOn(studiooauth.SurfaceAdmin); !slices.Equal(got, tc.want) {
				t.Fatalf("admin host offers %v, want %v", got, tc.want)
			}
		})
	}
}
