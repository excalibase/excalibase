package authz

import "testing"

func TestActionNamesItsService(t *testing.T) {
	cases := map[Action]string{
		"app:Deploy":            "app",
		"platform:ManageVault":  ServicePlatform,
		"self:ManageMFA":        ServiceSelf,
		"":                      "",
		"app":                   "",
		"app:":                  "",
		"app:deploy":            "",
		"app:Deploy:More":       "",
		"app:Deploy*":           "",
		"apps:Deploy":           "",
		":Deploy":               "",
		"App:Deploy":            "",
		"app:Deploy ":           "",
		"database:Get2":         "",
		"documentdb:ManageUser": "documentdb",
	}
	for action, want := range cases {
		if got := action.Service(); got != want {
			t.Errorf("%q: service %q, want %q", action, got, want)
		}
	}
}
