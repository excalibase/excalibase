package apphost_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func envNamed(names ...string) []apphost.EnvVar {
	env := make([]apphost.EnvVar, 0, len(names))
	for _, name := range names {
		value := "x"
		env = append(env, apphost.EnvVar{Name: name, Kind: apphost.KindLiteral, Value: &value})
	}
	return env
}

func TestCheckReservedEnvRefusesANewLoaderVariableAndSaysWhy(t *testing.T) {
	for _, name := range []string{"LD_PRELOAD", "LD_AUDIT"} {
		err := apphost.CheckReservedEnv(envNamed("MODE"), envNamed("MODE", name))
		if !errors.Is(err, apphost.ErrReservedEnvName) {
			t.Fatalf("%s: err = %v, want ErrReservedEnvName", name, err)
		}
		if !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "start") {
			t.Errorf("%s: the refusal must name the variable and why: %q", name, err)
		}
	}
}

func TestCheckReservedEnvLetsTheCustomersOwnNamesThrough(t *testing.T) {
	names := []string{"PATH", "PORT", "HOME", "LD_LIBRARY_PATH", "EXCALIBASE_URL", "EXCALIBASE_FOO", "ld_preload"}
	if err := apphost.CheckReservedEnv(nil, envNamed(names...)); err != nil {
		t.Fatalf("err = %v, want none", err)
	}
}

func TestCheckReservedEnvKeepsOrDropsWhatTheAppAlreadyHolds(t *testing.T) {
	held := envNamed("LD_PRELOAD", "MODE")
	for label, next := range map[string][]apphost.EnvVar{
		"kept":    envNamed("LD_PRELOAD", "MODE", "OTHER"),
		"removed": envNamed("MODE"),
	} {
		if err := apphost.CheckReservedEnv(held, next); err != nil {
			t.Errorf("%s: err = %v, want none", label, err)
		}
	}
	if err := apphost.CheckReservedEnv(held, envNamed("LD_PRELOAD", "LD_AUDIT")); !errors.Is(err, apphost.ErrReservedEnvName) {
		t.Errorf("holding one reserved name must not admit another: %v", err)
	}
}

func TestCheckReservedPreviewVariables(t *testing.T) {
	own := func(name string) apphost.PreviewVariable {
		return apphost.PreviewVariable{Name: name, From: apphost.PreviewFromOwn, Kind: apphost.KindSecret}
	}
	shared := apphost.PreviewVariable{Name: "LD_PRELOAD", From: apphost.PreviewFromApp}
	if err := apphost.CheckReservedPreviewVariables(nil, []apphost.PreviewVariable{own("LD_PRELOAD")}); !errors.Is(err, apphost.ErrReservedEnvName) {
		t.Errorf("a new own variable: err = %v, want ErrReservedEnvName", err)
	}
	if err := apphost.CheckReservedPreviewVariables([]apphost.PreviewVariable{own("LD_PRELOAD")}, []apphost.PreviewVariable{own("LD_PRELOAD")}); err != nil {
		t.Errorf("an own variable already held: err = %v, want none", err)
	}
	// Sharing copies what the app already runs with; the app's own rule decides what that may hold.
	if err := apphost.CheckReservedPreviewVariables(nil, []apphost.PreviewVariable{shared}); err != nil {
		t.Errorf("a shared variable: err = %v, want none", err)
	}
}
