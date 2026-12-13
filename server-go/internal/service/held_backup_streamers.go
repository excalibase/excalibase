package service

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// heldBackupTaker takes a held backup of a database its removal is about to tear down.
type heldBackupTaker interface {
	Write(ctx context.Context, inst *domain.DatabaseInstance) error
}

// SetHeldBackupWriter adds the held backup step to a removal that keeps backups (EXC-944).
func (s *ProvisioningService) SetHeldBackupWriter(writer heldBackupTaker) {
	s.heldBackups = writer
}

// SetHeldAppDiskWriter adds the held backup of app disks to a removal that keeps backups (EXC-944).
func (s *ProvisioningService) SetHeldAppDiskWriter(writer heldBackupTaker) { s.heldApps = writer }

// heldAppDiskSteps tars the app disks while the volumes stand, only when the backups are kept. The apps are stopped
// first: a disk is read with nothing writing to it, and a stop that fails fails the step, which the removal retries.
func (s *ProvisioningService) heldAppDiskSteps(deleteBackups bool) []deletionStep {
	if deleteBackups || s.heldApps == nil {
		return nil
	}
	return []deletionStep{{domain.DeletionStepWriteHeldAppDisks, func(ctx context.Context, inst *domain.DatabaseInstance) error {
		// With the flag off the removal is what it always was: the apps are not stopped early.
		if !features.Enabled(ctx, s.flags, features.HeldBackupWriter) {
			return nil
		}
		if err := s.stopWorkloads(ctx, inst.ProjectID); err != nil {
			return err
		}
		return s.heldApps.Write(ctx, inst)
	}}}
}

// SetHeldBackupWaker lets the held backup writer wake a serverless database that is asleep before it dumps it
// (EXC-944), and says whether there is a writer to give it to.
func (s *ProvisioningService) SetHeldBackupWaker(waker SleepingDatabaseWaker) bool {
	writer, ok := s.heldBackups.(*HeldBackupWriter)
	if !ok || writer == nil {
		return false
	}
	writer.SetWaker(waker)
	return true
}

// SetHeldBackupStarter lets the held backup writer start a database its project's deletion stopped before it dumps it
// (EXC-944), and says whether there is a writer to give it to.
func (s *ProvisioningService) SetHeldBackupStarter(starter StoppedDatabaseStarter) bool {
	writer, ok := s.heldBackups.(*HeldBackupWriter)
	if !ok || writer == nil {
		return false
	}
	writer.SetStarter(starter)
	return true
}

// heldBackupSteps dumps the database while it stands and its apps are already gone, only when its backups are kept.
func (s *ProvisioningService) heldBackupSteps(deleteBackups bool) []deletionStep {
	if deleteBackups || s.heldBackups == nil {
		return nil
	}
	return []deletionStep{{domain.DeletionStepWriteHeldBackup, s.heldBackups.Write}}
}

// PodDumpStreamer runs the dump in the database's primary pod.
type PodDumpStreamer struct{ client k8s.KubeClient }

func NewPodDumpStreamer(client k8s.KubeClient) *PodDumpStreamer {
	return &PodDumpStreamer{client: client}
}

func (p *PodDumpStreamer) StreamDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, dst io.Writer) error {
	pod, container, err := p.dumpHome(ctx, inst)
	if err != nil {
		return err
	}
	return p.client.StreamExecInPod(ctx, inst.Namespace, pod, container, cmd, nil, dst)
}

// ContainerDumpStreamer runs the dump in a single host's database container, whose id the row keeps as its namespace.
type ContainerDumpStreamer struct{ streamer ContainerStreamer }

func NewContainerDumpStreamer(streamer ContainerStreamer) *ContainerDumpStreamer {
	return &ContainerDumpStreamer{streamer: streamer}
}

func (c *ContainerDumpStreamer) StreamDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, dst io.Writer) error {
	if inst.Namespace == "" {
		return fmt.Errorf("database %s records no container", inst.ProjectID)
	}
	return c.streamer.StreamExec(ctx, inst.Namespace, cmd, dst)
}

// LoadDump runs a command in the database's primary pod with src on its stdin and its stdout in dst.
func (p *PodDumpStreamer) LoadDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, src io.Reader, dst io.Writer) error {
	pod, container, err := p.dumpHome(ctx, inst)
	if err != nil {
		return err
	}
	return p.client.StreamExecInPod(ctx, inst.Namespace, pod, container, cmd, src, dst)
}

var errContainerTakesNoInput = errors.New("the container streamer cannot feed a command's stdin")

// LoadDump runs a command in the database's container with src on its stdin and its stdout in dst.
func (c *ContainerDumpStreamer) LoadDump(ctx context.Context, inst *domain.DatabaseInstance, cmd []string, src io.Reader, dst io.Writer) error {
	if inst.Namespace == "" {
		return fmt.Errorf("database %s records no container", inst.ProjectID)
	}
	withInput, ok := c.streamer.(ContainerInputStreamer)
	if !ok {
		return errContainerTakesNoInput
	}
	return withInput.StreamExecInput(ctx, inst.Namespace, cmd, src, dst)
}
