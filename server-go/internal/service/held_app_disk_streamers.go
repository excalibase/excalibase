package service

import (
	"context"
	"fmt"
	"io"
	"math"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// heldAppDiskMount is where the disk is mounted in the pod that reads it.
const heldAppDiskMount = "/disk"

// heldAppDiskBody prints the mark only after tar exits 0 (heldShellCommand): a tar that skips an unreadable file
// exits 1, and an exec connection that drops reads as success in client-go.
const heldAppDiskBody = `tar "$@" && printf '%s' "$mark"`

// heldAppDiskCommand tars the disk's root to stdout, owners and modes kept.
func heldAppDiskCommand(mark string) []string {
	return heldShellCommand("sh", "", mark, nil, []string{"-cf", "-", "-C", heldAppDiskMount, "."}, heldAppDiskBody)
}

// AppDiskPods is what the Kubernetes client offers to read a disk from a pod that mounts it read-only.
type AppDiskPods interface {
	AppDiskExists(ctx context.Context, namespace, appID string, disk apphost.AppDisk) (bool, error)
	StreamAppDiskExec(ctx context.Context, namespace, appID string, disk apphost.AppDisk, opts k8s.DiskJobOptions, cmd []string, dst io.Writer) error
}

// PodAppDiskStreamer reads an app's disk on Kubernetes: a short pod mounts the claim read-only and tars it.
type PodAppDiskStreamer struct {
	client AppDiskPods
	opts   k8s.DiskJobOptions
}

func NewPodAppDiskStreamer(client AppDiskPods, opts k8s.DiskJobOptions) *PodAppDiskStreamer {
	return &PodAppDiskStreamer{client: client, opts: opts}
}

func (p *PodAppDiskStreamer) AppDiskExists(ctx context.Context, namespace, appID string, disk apphost.AppDisk) (bool, error) {
	return p.client.AppDiskExists(ctx, namespace, appID, disk)
}

func (p *PodAppDiskStreamer) StreamAppDisk(ctx context.Context, namespace, appID string, disk apphost.AppDisk, dst io.Writer) error {
	mark, err := newHeldMark()
	if err != nil {
		return err
	}
	// A write that fails (the size cap, a store that is gone) stops tar at once instead of letting it read the rest of the disk.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sink := &heldDumpSink{dst: &cancelOnError{dst: dst, cancel: cancel}, left: math.MaxInt64, mark: []byte(mark)}
	if err := p.client.StreamAppDiskExec(ctx, namespace, appID, disk, p.opts, heldAppDiskCommand(mark), sink); err != nil {
		if sink.err != nil {
			return sink.err
		}
		return err
	}
	if err := sink.finish(); err != nil {
		// No mark is a dropped exec stream, which may pass; tar exiting non-zero comes back as the exec's exit error.
		return fmt.Errorf("%w: tar: %w", k8s.ErrAppDiskJob, err)
	}
	return nil
}

// cancelOnError cancels a context when its destination fails.
type cancelOnError struct {
	dst    io.Writer
	cancel context.CancelFunc
}

func (c *cancelOnError) Write(p []byte) (int, error) {
	n, err := c.dst.Write(p)
	if err != nil {
		c.cancel()
	}
	return n, err
}
