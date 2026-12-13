package dockerapps

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/mount"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const readDiskVolume = "excalibase-vol-app-disk-app-01"

func diskWithFiles(t *testing.T, h *harness) {
	t.Helper()
	h.engine.toolOutput = func([]string) (string, int) { return "", 0 }
	if err := h.rt.CreateAppDisk(context.Background(), testDB, diskApp(), "", diskJobs); err != nil {
		t.Fatal(err)
	}
	h.engine.volumeFiles = map[string]map[string][]byte{readDiskVolume: {"/disk/data.db": []byte("rows"), "/disk/notes.txt": []byte("hello")}}
}

func tarFiles(t *testing.T, archive []byte) map[string]string {
	t.Helper()
	files := map[string]string{}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(reader)
		files[header.Name] = string(body)
	}
}

func TestStreamAppDiskWritesTheDisksFilesAsATarFromAReadOnlyToolContainer(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	var dst bytes.Buffer
	var mounted []mount.Mount
	h.engine.beforeArchive = func(c *fakeContainer) { mounted = c.host.Mounts }
	if err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, &dst); err != nil {
		t.Fatal(err)
	}
	files := tarFiles(t, dst.Bytes())
	if files["./data.db"] != "rows" || files["./notes.txt"] != "hello" {
		t.Fatalf("the disk's files: %v", files)
	}
	if len(h.engine.archiveReads) != 1 || h.engine.archiveReads[0] != "/disk/." {
		t.Fatalf("the disk's root is read: %v", h.engine.archiveReads)
	}
	if len(mounted) != 1 || mounted[0].Source != readDiskVolume || !mounted[0].ReadOnly || mounted[0].Target != "/disk" {
		t.Fatalf("the tool mounts the app's volume read-only: %+v", mounted)
	}
}

func TestStreamAppDiskRunsNoCommandAndLeavesNoToolContainerBehind(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	if err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.engine.containers {
		if c.config.Labels[labelComponent] == componentDiskTool {
			t.Fatalf("tool container %s left behind", c.name)
		}
		if c.starts != 0 {
			t.Fatalf("the reader container was started: %s", c.name)
		}
	}
	if len(h.engine.execs) != 0 {
		t.Fatalf("an archive read, not an exec: %v", h.engine.execs)
	}
}

func TestStreamAppDiskCarriesTheOwnerLabelsTheProxyRequiresToMountTheDisk(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	var labels map[string]string
	var network string
	h.engine.beforeArchive = func(c *fakeContainer) { labels, network = c.config.Labels, string(c.host.NetworkMode) }
	if err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, io.Discard); err != nil {
		t.Fatal(err)
	}
	if labels[labelProject] != testProject || labels[labelApp] != "app-01" || network != "none" {
		t.Fatalf("labels %v on network %q", labels, network)
	}
}

func TestStreamAppDiskWithoutAVolumeSaysSoAndStartsNothing(t *testing.T) {
	h := newHarness(t, nil)
	err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, io.Discard)
	if !errors.Is(err, k8s.ErrAppDiskNotCreated) || len(h.engine.archiveReads) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestAnArchiveReadThatFailsFailsTheStreamAndRemovesTheToolContainer(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	h.engine.failArchive = errdefs.ErrUnavailable.WithMessage("engine gone")
	err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, io.Discard)
	if !errors.Is(err, k8s.ErrAppDiskJob) || !strings.Contains(err.Error(), "engine gone") {
		t.Fatalf("%v", err)
	}
	for _, c := range h.engine.containers {
		if c.config.Labels[labelComponent] == componentDiskTool {
			t.Fatalf("tool container %s left behind", c.name)
		}
	}
}

func TestADestinationThatFailsFailsTheStream(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	if err := h.rt.StreamAppDisk(context.Background(), testDB, "app-01", *diskApp().Disk, failingDst{}); !errors.Is(err, k8s.ErrAppDiskJob) {
		t.Fatalf("%v", err)
	}
}

type failingDst struct{}

func (failingDst) Write([]byte) (int, error) { return 0, errors.New("store refused") }

func TestStreamAppDiskRefusesANamespaceOfAnotherProject(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	if err := h.rt.StreamAppDisk(context.Background(), "no-such-namespace", "app-01", *diskApp().Disk, io.Discard); err == nil {
		t.Fatal("a disk is read only in the scope of its own project")
	}
	if len(h.engine.archiveReads) != 0 {
		t.Fatal("nothing is read")
	}
}

func TestAppDiskExistsOnAHost(t *testing.T) {
	h := newHarness(t, nil)
	disk := *diskApp().Disk
	if ok, err := h.rt.AppDiskExists(context.Background(), testDB, "app-01", disk); err != nil || ok {
		t.Fatalf("before creation: %v %v", ok, err)
	}
	diskWithFiles(t, h)
	if ok, err := h.rt.AppDiskExists(context.Background(), testDB, "app-01", disk); err != nil || !ok {
		t.Fatalf("after creation: %v %v", ok, err)
	}
}

func TestAVolumeTheEngineCannotAnswerAboutIsAnErrorNotNoDisk(t *testing.T) {
	h := newHarness(t, nil)
	diskWithFiles(t, h)
	h.engine.volumeInspectErr = errdefs.ErrUnavailable.WithMessage("engine busy")
	if ok, err := h.rt.AppDiskExists(context.Background(), testDB, "app-01", *diskApp().Disk); err == nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
}
