package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testgroups"
)

func TestThePlanHasOneLinePerPackage(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":             "module example.com/m\n",
		"internal/a_test.go": "package a\nfunc TestA(t *testing.T) {}\n",
		"internal/b_test.go": "//go:build integration\n\npackage a\nfunc TestB(t *testing.T) {}\n",
		"internal/c_test.go": "//go:build live\n\npackage a\nfunc TestC(t *testing.T) {}\n",
	} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for group, want := range map[testgroups.Group]string{
		testgroups.Unit:        "./internal\tall\t.\t1\n",
		testgroups.Integration: "./internal\t-run\t^(TestB)$\t1\n",
	} {
		var out strings.Builder
		if err := plan(&out, root, group); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("%s: got %q", group, out.String())
		}
	}
}

func TestAnUnknownGroupOrAModuleThatCannotBeReadIsAnError(t *testing.T) {
	for _, group := range []testgroups.Group{"database", testgroups.Unit} {
		if err := plan(&strings.Builder{}, t.TempDir(), group); err == nil {
			t.Errorf("%s was accepted", group)
		}
	}
}
