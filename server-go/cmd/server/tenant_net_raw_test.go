package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-683: the boot log and the operator's command name the tenant containers that still hold NET_RAW, and recreate
// one only when asked.

type cliCaps struct {
	held      []provisioner.NetRawContainer
	failOn    string
	recreated []string
}

func (c *cliCaps) ContainersWithNetRaw(context.Context) ([]provisioner.NetRawContainer, error) {
	return c.held, nil
}

func (c *cliCaps) RecreateWithoutNetRaw(_ context.Context, name string) error {
	if name == c.failOn {
		return errors.New("recreate failed and was undone")
	}
	c.recreated = append(c.recreated, name)
	return nil
}

func TestNetRawWarningNamesEveryDatabase(t *testing.T) {
	if netRawWarning(nil) != "" {
		t.Fatal("a warning with nothing to warn of")
	}
	line := netRawWarning([]provisioner.NetRawContainer{{Name: "excalibase-a-postgres"}, {Name: "excalibase-b-postgres"}})
	for _, want := range []string{"2 tenant container(s)", "excalibase-a-postgres", "excalibase-b-postgres", "only when you ask"} {
		if !strings.Contains(line, want) {
			t.Errorf("the warning lacks %q: %s", want, line)
		}
	}
}

func TestTenantsCLIStatusSaysWhichAndExitsNonZero(t *testing.T) {
	caps := &cliCaps{held: []provisioner.NetRawContainer{{Name: "excalibase-a-postgres", Running: true}}}
	var out, errOut bytes.Buffer
	if code := runTenantsCLI(context.Background(), caps, []string{"status"}, &out, &errOut); code == 0 || !strings.Contains(out.String(), "excalibase-a-postgres\trunning\tholds NET_RAW") {
		t.Fatalf("%d %q", code, out.String())
	}
	out.Reset()
	if code := runTenantsCLI(context.Background(), &cliCaps{}, []string{"status"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "no tenant container holds NET_RAW") {
		t.Fatalf("clean status: %d %q", code, out.String())
	}
}

func TestTenantsCLIRecreatesOnlyWhatIsAskedAndListed(t *testing.T) {
	held := []provisioner.NetRawContainer{{Name: "excalibase-a-postgres"}, {Name: "excalibase-b-postgres"}}
	var out, errOut bytes.Buffer
	caps := &cliCaps{held: held}
	if code := runTenantsCLI(context.Background(), caps, []string{"recreate", "excalibase-b-postgres"}, &out, &errOut); code != 0 || len(caps.recreated) != 1 || caps.recreated[0] != "excalibase-b-postgres" {
		t.Fatalf("%d recreated %v %s", code, caps.recreated, errOut.String())
	}
	caps = &cliCaps{held: held}
	if code := runTenantsCLI(context.Background(), caps, []string{"recreate", "excalibase-provisioning"}, &out, &errOut); code == 0 || len(caps.recreated) != 0 {
		t.Fatalf("a container that is not listed was recreated: %d %v", code, caps.recreated)
	}
	caps = &cliCaps{held: held}
	if code := runTenantsCLI(context.Background(), caps, []string{"recreate", "--all"}, &out, &errOut); code != 0 || len(caps.recreated) != 2 {
		t.Fatalf("--all: %d %v", code, caps.recreated)
	}
	// The first failure stops the run: the rest are left as they were.
	caps = &cliCaps{held: held, failOn: "excalibase-a-postgres"}
	if code := runTenantsCLI(context.Background(), caps, []string{"recreate", "--all"}, &out, &errOut); code == 0 || len(caps.recreated) != 0 {
		t.Fatalf("a failure did not stop the run: %d %v", code, caps.recreated)
	}
	for _, bad := range [][]string{nil, {"recreate"}, {"status", "x"}, {"drop"}} {
		caps = &cliCaps{held: held}
		if code := runTenantsCLI(context.Background(), caps, bad, &out, &errOut); code == 0 || len(caps.recreated) != 0 {
			t.Errorf("%v: %d %v", bad, code, caps.recreated)
		}
	}
}
