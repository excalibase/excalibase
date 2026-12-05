package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// Without a document watcher image the set-up could never finish, so it must
// not restart the project's database first.
func TestSettingUpWithoutTheDocumentWatcherImageRestartsNothing(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{walLevel: "replica"}, true)
	pg := provisioner.NewDockerPostgreSQLProvisioner(docker)
	pg.SetWatcher(provisioner.DockerWatcherConfig{Image: singleHostWatcherImage,
		NatsURL: "nats://nats:4222", Network: "excalibase-cdc", Stream: "CDC"})
	h.svc.factory = provisioner.NewFactory(pg)
	inst := singleHostDocumentProject(t, h)

	_, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true)
	if !errors.Is(err, provisioner.ErrDocumentWatcherImageUnset) {
		t.Fatalf("err %v, want the missing image named", err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("a set-up that cannot finish touched the project: %v", docker.calls)
	}
}

func TestSettingUpIsRefusedWhileTheOrgOwnerIsSuspended(t *testing.T) {
	h, docker := singleHostDocuments(t, documentDBAnswers{walLevel: "replica"}, true)
	inst := singleHostDocumentProject(t, h)
	suspendedOwnerGuard(h.svc, inst.OrgID)

	_, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true)
	if !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v, want ErrOrgSuspended", err)
	}
	if len(docker.calls) != 0 {
		t.Fatalf("a suspended org's project was changed: %v", docker.calls)
	}
}

func TestSettingUpAClusterWithoutTheDocumentWatcherImageRunsNothing(t *testing.T) {
	h, inst, _ := clusterDocuments(t, documentDBAnswers{walLevel: "logical"})
	pg := provisioner.NewPostgreSQLProvisioner(h.kube, "/charts/excalibase-watcher")
	pg.SetWatcherImage("excalibase/excalibase-watcher-go:1.0.0")
	h.svc.factory = provisioner.NewFactory(pg)

	_, err := h.svc.EnableDocumentDBRealtime(context.Background(), inst.ProjectID, true)
	if !errors.Is(err, provisioner.ErrDocumentWatcherImageUnset) {
		t.Fatalf("err %v, want the missing image named", err)
	}
	if len(h.kube.ExecCommands) != 0 {
		t.Fatalf("a set-up that cannot finish ran %v", h.kube.ExecCommands)
	}
}
