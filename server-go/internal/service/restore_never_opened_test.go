package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

type saidDocker struct {
	provisioner.DockerClient
	says    []string // one per read; the last repeats
	readErr error
	stopErr error
	stopped bool
}

func (d *saidDocker) ContainerOutput(context.Context, string) (string, error) {
	said := d.says[0]
	if len(d.says) > 1 {
		d.says = d.says[1:]
	}
	return said, d.readErr
}

func (d *saidDocker) StopContainer(context.Context, string) error {
	d.stopped = true
	return d.stopErr
}

func TestOnlyADatabaseProvenNeverToHaveOpenedIsSaidSo(t *testing.T) {
	const verdict = "LOG:  database system is ready to accept read-only connections\n2026 UTC [1] " + recoveryNotReachedLine + "\n"
	for name, c := range map[string]struct {
		docker *saidDocker
		proven bool
	}{
		"recovery ended before the target": {&saidDocker{says: []string{verdict}}, true},
		"it opened as well":                {&saidDocker{says: []string{verdict + "LOG:  database system is ready to accept connections\n"}}, false},
		"it left recovery":                 {&saidDocker{says: []string{verdict + "LOG:  archive recovery complete\n"}}, false},
		"it took a new timeline":           {&saidDocker{says: []string{verdict + "LOG:  selected new timeline ID: 2\n"}}, false},
		"it says nothing":                  {&saidDocker{says: []string{""}}, false},
		"it stopped for another reason":    {&saidDocker{says: []string{"FATAL:  out of memory\n"}}, false},
		"the words without the verdict":    {&saidDocker{says: []string{"LOG:  statement: select '" + recoveryNotReachedMessage + "'\n"}}, false},
		"its output cannot be read":        {&saidDocker{says: []string{verdict}, readErr: errors.New("gone")}, false},
		"it cannot be stopped":             {&saidDocker{says: []string{verdict}, stopErr: errors.New("busy")}, false},
		"it opened before the stop":        {&saidDocker{says: []string{verdict, verdict + "LOG:  archive recovery complete\n"}}, false},
	} {
		if got := neverOpened(context.Background(), c.docker, "c"); got != c.proven {
			t.Errorf("%s: proven=%v", name, got)
		}
	}
	// An engine whose output cannot be asked for proves nothing.
	if neverOpened(context.Background(), &statesDocker{}, "c") {
		t.Error("proven without any output")
	}
}

// downDocker is a recovery container the engine reports down, whatever its log holds.
type downDocker struct{ saidDocker }

func (d *downDocker) WaitForHealthy(context.Context, string) error { return nil }

func (d *downDocker) ExecInContainer(context.Context, string, []string) (int, error) { return 1, nil }

func (d *downDocker) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return provisioner.ContainerState{Found: true}, nil
}

// Being down is not Postgres's verdict: without the line in this container's own log, nothing is proven.
func TestAContainerDownWithoutTheVerdictIsNotSaidNeverToHaveOpened(t *testing.T) {
	for said, proven := range map[string]bool{"FATAL:  out of memory\n": false, recoveryNotReachedLine + "\n": true} {
		docker := &downDocker{saidDocker{says: []string{said}}}
		seeded := recovered{containerID: "c", spec: restoreContainerSpec{req: positions()["xid"]}}
		err := (&DockerBackupAdapter{}).waitForRecovery(context.Background(), docker, seeded)
		if !errors.Is(err, errRecoveryKeepsStopping) || errors.Is(err, ErrNeverOpened) != proven {
			t.Errorf("%q: %v", said, err)
		}
	}
}
