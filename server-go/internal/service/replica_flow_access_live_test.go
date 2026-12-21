//go:build live

package service

import (
	"database/sql"
	"io"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-1097: what Studio and an outside client need of a promoted database.

// forwardPrimary opens a local port to the project's primary pod and returns it.
func (lab *failureLab) forwardPrimary(t *testing.T, inst *domain.DatabaseInstance) string {
	t.Helper()
	config, err := clientcmd.BuildConfigFromFlags("", os.Getenv("KUBECONFIG"))
	if err != nil {
		t.Fatalf("rest config: %v", err)
	}
	transport, upgrader, err := spdy.RoundTripperFor(config)
	if err != nil {
		t.Fatalf("transport: %v", err)
	}
	url := lab.doc.cs.CoreV1().RESTClient().Post().Resource("pods").Namespace(inst.Namespace).
		Name(inst.Infra.PostgresPrimaryPod()).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	stop, ready := make(chan struct{}), make(chan struct{})
	forwarder, err := portforward.New(dialer, []string{"0:5432"}, stop, ready, io.Discard, io.Discard)
	if err != nil {
		t.Fatalf("port forward: %v", err)
	}
	failed := make(chan error, 1)
	go func() { failed <- forwarder.ForwardPorts() }()
	t.Cleanup(func() { close(stop) })
	select {
	case <-ready:
	case err := <-failed:
		t.Fatalf("port forward: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("port forward did not start")
	}
	ports, err := forwarder.GetPorts()
	if err != nil {
		t.Fatal(err)
	}
	return strconv.Itoa(int(ports[0].Local))
}

const ciliumPolicyCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: ciliumnetworkpolicies.cilium.io
spec:
  group: cilium.io
  scope: Namespaced
  names: {plural: ciliumnetworkpolicies, singular: ciliumnetworkpolicy, kind: CiliumNetworkPolicy}
  versions:
    - name: v2
      served: true
      storage: true
      schema:
        openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}
`

func requireAnswers(t *testing.T, db *sql.DB, err error, role string) {
	t.Helper()
	if err != nil {
		t.Errorf("open as %s: %v", role, err)
		return
	}
	var who string
	if err := db.QueryRow("SELECT current_user").Scan(&who); err != nil || who != role {
		t.Errorf("sign in as %s: %q, %v", role, who, err)
	}
}

// expectPlatformLogins signs each platform role in over the network with the login filed for it, and opens the
// pools Studio and the scheduler use. Each sign-in has a forward of its own: one ends with the connection it carried.
func (lab *failureLab) expectPlatformLogins(t *testing.T, promoted *domain.DatabaseInstance) {
	t.Helper()
	overrides := func() projectdb.Overrides {
		return projectdb.Overrides{Host: "127.0.0.1", Port: lab.forwardPrimary(t, promoted), SSLMode: "require"}
	}
	filed := lab.loginsOf(t, promoted.ProjectID)
	for _, role := range tenantcert.PlatformRoles {
		dsn, err := projectdb.DSNFor(filed[role], overrides())
		if err != nil {
			t.Errorf("%s has no usable login: %v", role, err)
			continue
		}
		db, err := sql.Open("postgres", dsn)
		requireAnswers(t, db, err, role)
		if db != nil {
			_ = db.Close()
		}
	}
	studio := projectdb.NewOpener(lab.store, lab.vault, overrides(), projectdb.PoolLimits{})
	defer studio.Close()
	db, err := studio.Open(lab.ctx, promoted.ProjectID)
	requireAnswers(t, db, err, roleApp)
	scheduler := projectdb.NewOpener(lab.store, lab.vault, overrides(), projectdb.PoolLimits{})
	defer scheduler.Close()
	db, err = scheduler.OpenScheduler(lab.ctx, promoted.ProjectID)
	requireAnswers(t, db, err, roleScheduler)
}

// expectPublishedAfterResume opens the public endpoint, pauses and resumes, and reads what a client is then told.
func (lab *failureLab) expectPublishedAfterResume(t *testing.T, promoted *domain.DatabaseInstance) {
	t.Helper()
	// Plain k3s has no Cilium: the public ingress policy only needs its type to be accepted.
	lab.backup.applyFile(t, "/tmp/cilium-policy-crd.yaml", ciliumPolicyCRD)
	lab.doc.kubectl(t, "wait", "--for=condition=established", "--timeout=60s", "crd/ciliumnetworkpolicies.cilium.io")
	lab.svc.SetNatsCredentialMinter(NewNatsCredentialMinter(newFakeNatsCredStore()))
	endpoints := NewDBEndpointService(DBEndpointServiceConfig{
		Endpoints: lab.store, Instances: lab.store, Kube: lab.doc.client,
		DomainSuffix: "db.example.test", Ports: domain.PortRange{Min: 31000, Max: 31010}, Quarantine: time.Minute,
	})
	describe := func(when string) {
		view, err := endpoints.Describe(lab.ctx, promoted.ProjectID)
		if err != nil {
			t.Fatalf("%s: describe: %v", when, err)
		}
		row := lab.row(t, promoted.ProjectID)
		t.Logf("%s: status %s step %q available %v ca %d bytes", when, row.Status, row.CurrentStep, view.Available, len(view.CACertificate))
		if row.Status != string(domain.StatusActive) || !view.Available || view.CACertificate == "" {
			t.Errorf("%s: an outside client cannot connect: status %s, available %v, ca %d bytes", when, row.Status, view.Available, len(view.CACertificate))
		}
	}
	if _, err := endpoints.SetPublic(lab.ctx, promoted.ProjectID, true); err != nil {
		t.Fatalf("open the public endpoint: %v", err)
	}
	describe("opened")
	pauses := NewPauseService(PauseServiceConfig{
		Instances:   lab.store,
		Pausers:     map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: provisioner.NewPostgreSQLProvisioner(lab.doc.client, "")},
		Replication: lab.svc,
		Endpoints:   endpoints,
	})
	if err := pauses.Pause(lab.ctx, promoted.ProjectID, "test"); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := pauses.Resume(lab.ctx, promoted.ProjectID); err != nil {
		t.Errorf("resume: %v", err)
	}
	describe("resumed")
}
