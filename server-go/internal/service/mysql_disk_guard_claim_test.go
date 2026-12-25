package service

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// liftingPods lifts the hold while a revoke is under way, as the second loop can.
type liftingPods struct {
	*guardPods
	lift func()
}

func (p *liftingPods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil {
		return p.guardPods.StreamExecInPod(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	statements, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	if lift := p.lift; lift != nil && strings.HasPrefix(string(statements), "REVOKE") {
		p.lift = nil
		lift()
	}
	return p.guardPods.StreamExecInPod(ctx, namespace, pod, container, cmd, strings.NewReader(string(statements)), stdout)
}

// A lift that lands during a revoke must not leave the logins without rights and no note of a hold.
func TestMySQLGuardRevokeAndLiftDoNotCross(t *testing.T) {
	lab := newMySQLGuardLab(t)
	pods := &liftingPods{guardPods: lab.pods}
	lab.guard.adapter.SetPodStreamer(pods)
	lab.pods.data = 6 * gib
	lab.look()
	lab.look()
	if !lab.held() {
		t.Fatal("not held")
	}
	pods.lift = func() {
		if _, err := lab.guard.lift(context.Background(), lab.inst); err != nil {
			t.Errorf("lift: %v", err)
		}
	}
	lab.look()
	last := ""
	for _, statement := range lab.pods.ran {
		if strings.HasPrefix(statement, "GRANT") || strings.HasPrefix(statement, "REVOKE") {
			last = statement[:5]
		}
	}
	if !lab.held() && last != "GRANT" {
		t.Fatalf("no hold noted, and the last change of rights was %q", last)
	}
}

// The note is read again under the claim: a hold already lifted takes nothing away.
func TestMySQLGuardRevokesNothingOnceTheHoldIsGone(t *testing.T) {
	lab := newMySQLGuardLab(t)
	lab.pods.data = 6 * gib
	lab.look()
	lab.look()
	stale := lab.mock.CRDs[sourceClusterKey].DeepCopy()
	if _, err := lab.guard.lift(context.Background(), lab.inst); err != nil {
		t.Fatal(err)
	}
	before := lab.pods.did("REVOKE")
	if err := lab.guard.revoke(context.Background(), lab.inst, stale); err != nil {
		t.Fatal(err)
	}
	if after := lab.pods.did("REVOKE"); after != before {
		t.Fatalf("revoked %d more times after the lift", after-before)
	}
}

// The query that reads every table's statistics runs only when the files are near the plan's disk.
func TestMySQLGuardAsksForStatisticsOnlyNearTheLimit(t *testing.T) {
	for files, asks := range map[string]bool{"1000000": false, "5100000": true} {
		dir := t.TempDir()
		marker := filepath.Join(dir, "asked")
		for name, script := range map[string]string{
			"df": "echo x", "du": "echo '" + files + "\tdata'", "mysql": "touch " + marker + "; echo 0",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		command := exec.Command("sh", "-c", mysqlDiskScript(5*gib))
		command.Env = []string{"PATH=" + dir + ":/usr/bin:/bin"}
		out, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(marker)
		if asked := statErr == nil; asked != asks || len(strings.Split(strings.TrimSpace(string(out)), "\n")) != 3 {
			t.Errorf("files %s KiB: asked %v, output %q", files, asked, out)
		}
	}
}
