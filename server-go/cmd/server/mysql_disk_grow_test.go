package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	corev1 "k8s.io/api/core/v1"
)

// EXC-1244: a MySQL disk grows through the real router over the real service; only the cluster is simulated.

// diskRecording adds the disk record the offline store lacks.
type diskRecording struct{ copiesRecording }

func (s diskRecording) UpdateStorageSizeIfStatus(id, size, expected string) error {
	inst := s.Items[id]
	if inst == nil {
		return storage.ErrProjectNotFound
	}
	if inst.Status != expected {
		return storage.ErrProjectStatusChanged
	}
	inst.StorageSize = size
	return nil
}

// UpdateIfStatus keeps the recorded disk, as the real stores do.
func (s diskRecording) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	kept := inst.Clone()
	if stored := s.Items[inst.ProjectID]; stored != nil {
		kept.StorageSize = stored.StorageSize
	}
	return s.copiesRecording.UpdateIfStatus(kept, expected)
}

// busyProject is a project another operation holds.
type busyProject struct{}

func (busyProject) Claim(context.Context, string, service.ProjectOperation) (func(), bool, error) {
	return nil, false, nil
}

type mysqlDiskLab struct {
	t         *testing.T
	url       string
	svc       *service.ProvisioningService
	mock      *k8s.MockClient
	instances *fakestore.Instances
	orgs      *fakestore.Orgs
}

// newMySQLDiskLab is a 5Gi MySQL database of a Standard organization with an admin, a developer, a
// viewer and a read-only token of the admin.
func newMySQLDiskLab(t *testing.T) *mysqlDiskLab {
	t.Helper()
	lab := &mysqlDiskLab{t: t}
	server, _ := mcpServerTweaked(t, features.NewStatic(features.All()...), func(deps *handlerDeps, instances *fakestore.Instances, orgs *fakestore.Orgs) {
		lab.svc, lab.mock = oneCopyMySQLOn(t, instances, orgs, diskRecording{copiesRecording{instances}})
		lab.instances, lab.orgs = instances, orgs
		instances.Items[matrixProjectA].StorageSize = "5Gi"
		deps.provHandler = handler.NewProvisioningHandler(lab.svc, orgs)
	})
	lab.url = server.URL
	return lab
}

func (l *mysqlDiskLab) grow(token, project, size string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(http.MethodPost, l.url+"/api/provision/"+project+"/storage", bytes.NewBufferString(`{"size":"`+size+`"}`))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testutil.FixtureToken(token))
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res.StatusCode, body
}

func (l *mysqlDiskLab) cluster() string {
	l.t.Helper()
	cluster := l.mock.CRDs["ns-mysql/"+k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))]
	raw, err := json.Marshal(cluster.Object)
	if err != nil {
		l.t.Fatal(err)
	}
	return string(raw) + " record " + l.instances.Items[matrixProjectA].StorageSize
}

func (l *mysqlDiskLab) disk() string {
	l.t.Helper()
	disk, err := k8s.MySQLPlanDisk(l.mock.CRDs["ns-mysql/"+k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))])
	if err != nil {
		l.t.Fatal(err)
	}
	return disk.String()
}

func TestMySQLDiskGrowsThroughTheRealRouter(t *testing.T) {
	lab := newMySQLDiskLab(t)
	lab.asAdmin()
	code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi")
	if code != http.StatusOK || got["storageSize"] != "60Gi" {
		t.Fatalf("an admin growing a MySQL disk: %d %v", code, got)
	}
	if lab.disk() != "60Gi" || lab.instances.Items[matrixProjectA].StorageSize != "60Gi" {
		t.Errorf("cluster %s, record %s", lab.disk(), lab.instances.Items[matrixProjectA].StorageSize)
	}
}

// asAdmin makes the holder of mcpDevPAT and mcpReadPAT an Admin; until then they are a Developer.
func (l *mysqlDiskLab) asAdmin() { l.orgs.AddMember(matrixOrgA, matrixDevID, domain.OrgRoleAdmin) }

func TestMySQLDiskGrowRefusalsChangeNothing(t *testing.T) {
	record := func(l *mysqlDiskLab) *domain.DatabaseInstance { return l.instances.Items[matrixProjectA] }
	cases := []struct {
		name, token, project, size string
		developer                  bool
		arrange                    func(*mysqlDiskLab)
		code                       int
		says                       string
	}{
		{name: "developer", developer: true, code: http.StatusForbidden},
		{name: "viewer", token: mcpViewPAT, code: http.StatusForbidden},
		{name: "read-only token", token: mcpReadPAT, code: http.StatusForbidden},
		{name: "another organization", project: matrixProjectB, code: http.StatusNotFound},
		{name: "Free plan", arrange: func(l *mysqlDiskLab) { record(l).Tier = domain.Free }, code: http.StatusConflict, says: "plan allows up to"},
		{name: "smaller", size: "4Gi", code: http.StatusBadRequest, says: "only grow"},
		{name: "same size", size: "5Gi", code: http.StatusBadRequest, says: "only grow"},
		{name: "above the plan", size: "501Gi", code: http.StatusConflict, says: "plan allows up to"},
		{name: "not a size", size: "lots", code: http.StatusBadRequest, says: "gibibytes"},
		{name: "paused", arrange: func(l *mysqlDiskLab) { record(l).Status = "PAUSED" }, code: http.StatusConflict},
		{name: "another operation running", arrange: func(l *mysqlDiskLab) { l.svc.SetOperationClaimer(busyProject{}) }, code: http.StatusConflict},
		{name: "a server without room", arrange: func(l *mysqlDiskLab) { l.placeOnFullServer() }, code: http.StatusConflict, says: "room"},
		{name: "a storage class that cannot grow", arrange: func(l *mysqlDiskLab) { l.mock.VolumeExpansionError = k8s.ErrVolumeExpansionUnsupported }, code: http.StatusConflict, says: "on this platform"},
		{name: "single host", arrange: func(l *mysqlDiskLab) { record(l).DeploymentMode = domain.ModeDocker }, code: http.StatusBadRequest, says: "Kubernetes"},
		{name: "new copies filling", arrange: func(l *mysqlDiskLab) { l.markFilling() }, code: http.StatusConflict, says: "copies are still filling"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMySQLDiskLab(t)
			if !tc.developer {
				lab.asAdmin()
			}
			if tc.arrange != nil {
				tc.arrange(lab)
			}
			token, project, size := cmp.Or(tc.token, mcpDevPAT), cmp.Or(tc.project, matrixProjectA), cmp.Or(tc.size, "60Gi")
			before := lab.cluster()
			code, got := lab.grow(token, project, size)
			if code != tc.code || !strings.Contains(fmt.Sprint(got["error"]), tc.says) {
				t.Errorf("%d %v, want %d with %q", code, got, tc.code, tc.says)
			}
			if after := lab.cluster(); after != before {
				t.Errorf("a refused growth changed something:\n%s\n%s", before, after)
			}
		})
	}
}

// placeOnFullServer puts the database's pod on a server with 1Gi left.
func (l *mysqlDiskLab) placeOnFullServer() {
	l.svc.SetStorageClassPolicy(config.StorageClassPolicy{Default: "tenant"})
	l.mock.Pods["ns-mysql"] = []corev1.Pod{{Spec: corev1.PodSpec{NodeName: "n0"}}}
	l.mock.VolumeRoom = map[string]int64{"n0": 1 << 30, "n1": 500 << 30, "n2": 500 << 30}
}

func (l *mysqlDiskLab) markFilling() {
	key := "ns-mysql/" + k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))
	l.mock.CRDs[key] = k8s.WithCopiesMark(l.mock.CRDs[key], k8s.CopiesFilling)
}
