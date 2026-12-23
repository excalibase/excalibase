package apphost

import (
	"encoding/json"
	"strings"
	"testing"
)

const heldPath = "projects/proj-1/apps/web/env/TOKEN"

func storedEnv() []EnvVar {
	literal := "plain"
	return []EnvVar{
		{Name: "PATHISH", Kind: KindLiteral, Value: &literal},
		{Name: "TOKEN", Kind: KindSecret, Secret: &SecretRef{Path: heldPath, Key: "value"}},
	}
}

func TestWithoutSecretPaths_NamesTheKeyAndNeverWhereItIsKept(t *testing.T) {
	app := &App{Name: "web", Env: storedEnv()}

	shown := app.WithoutSecretPaths()

	raw, err := json.Marshal(shown)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), heldPath) || strings.Contains(string(raw), `"path"`) {
		t.Errorf("the customer's view names the stored place: %s", raw)
	}
	if ref := shown.Env[1].Secret; ref == nil || ref.Key != "value" {
		t.Errorf("the view must still say the variable is held: %+v", ref)
	}
	if shown.Env[0].Value == nil || *shown.Env[0].Value != "plain" {
		t.Errorf("a plain variable is shown as it is: %+v", shown.Env[0])
	}
	if app.Env[1].Secret.Path != heldPath {
		t.Error("the stored app was changed")
	}
}

func TestKeepStoredSecretPaths_AnEditSentBackAsReadKeepsThePath(t *testing.T) {
	cases := map[string]struct {
		sent EnvVar
		want string
	}{
		"as read":                 {EnvVar{Name: "TOKEN", Kind: KindSecret, Secret: &SecretRef{Key: "value"}}, heldPath},
		"another key":             {EnvVar{Name: "TOKEN", Kind: KindSecret, Secret: &SecretRef{Key: "other"}}, ""},
		"a new name":              {EnvVar{Name: "OTHER", Kind: KindSecret, Secret: &SecretRef{Key: "value"}}, ""},
		"not held as a secret":    {EnvVar{Name: "PATHISH", Kind: KindSecret, Secret: &SecretRef{Key: "value"}}, ""},
		"a path the sender chose": {EnvVar{Name: "TOKEN", Kind: KindSecret, Secret: &SecretRef{Path: "projects/proj-1/x", Key: "value"}}, "projects/proj-1/x"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			sent := []EnvVar{tc.sent}

			kept := KeepStoredSecretPaths(storedEnv(), sent)

			if got := kept[0].Secret.Path; got != tc.want {
				t.Errorf("path = %q, want %q", got, tc.want)
			}
			if tc.want == heldPath && sent[0].Secret.Path != "" {
				t.Error("what was sent was changed")
			}
		})
	}
}
