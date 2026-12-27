package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// EXC-1244: a MySQL project moves onto its organization's plan through the real router over the real
// service; only the cluster is simulated.

// onFreeSize is the lab's 5Gi database still on the Free plan in an organization that is on Standard.
func (l *mysqlDiskLab) onFreeSize() {
	l.instances.Items[matrixProjectA].Tier = domain.Free
}

func (l *mysqlDiskLab) move(token, project, body string) (int, map[string]any) {
	l.t.Helper()
	req, err := http.NewRequest(http.MethodPost, l.url+"/api/provision/"+project+"/tier", bytes.NewBufferString(body))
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
	var got map[string]any
	_ = json.NewDecoder(res.Body).Decode(&got)
	return res.StatusCode, got
}

// everything is the whole of what the cluster holds and what the project's record says.
func (l *mysqlDiskLab) everything() string {
	l.t.Helper()
	raw, err := json.Marshal(l.mock.CRDs)
	if err != nil {
		l.t.Fatal(err)
	}
	record := l.instances.Items[matrixProjectA]
	return fmt.Sprintf("%s record %s %s", raw, record.StorageSize, record.Tier)
}

func (l *mysqlDiskLab) clusterSays() *struct{ cpu, memory, disk string } {
	l.t.Helper()
	cluster := l.mock.CRDs["ns-mysql/"+k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))]
	cpu, memory := k8s.MySQLClusterResources(cluster)
	return &struct{ cpu, memory, disk string }{cpu, memory, l.disk()}
}

const toStandard = `{"tier":"STANDARD","acceptRestart":true}`

func TestMySQLPlanMoveThroughTheRealRouter(t *testing.T) {
	lab := newMySQLDiskLab(t)
	lab.asAdmin()
	lab.onFreeSize()
	code, got := lab.move(mcpDevPAT, matrixProjectA, toStandard)
	if code != http.StatusOK || got["tier"] != "STANDARD" || got["storageSize"] != "50Gi" {
		t.Fatalf("an admin moving a MySQL database: %d %v", code, got)
	}
	moved := lab.clusterSays()
	if moved.cpu != "2" || moved.memory != "4Gi" || moved.disk != "50Gi" {
		t.Errorf("cluster %+v", *moved)
	}
	record := lab.instances.Items[matrixProjectA]
	if record.Tier != domain.Standard || record.StorageSize != "50Gi" {
		t.Errorf("record %s %s", record.Tier, record.StorageSize)
	}
}

func TestMySQLPlanMoveRefusalsChangeNothing(t *testing.T) {
	record := func(l *mysqlDiskLab) *domain.DatabaseInstance { return l.instances.Items[matrixProjectA] }
	// toFree is the organization gone back to Free while the database keeps Standard.
	toFree := func(l *mysqlDiskLab) {
		record(l).Tier = domain.Standard
		l.orgs.AddOrg(matrixOrgA, domain.Free)
		l.asAdmin()
	}
	const freeBody = `{"tier":"FREE","acceptRestart":true}`
	cases := []struct {
		name, token, project, body string
		developer                  bool
		arrange                    func(*mysqlDiskLab)
		code                       int
		says                       string
	}{
		{name: "developer", developer: true, code: http.StatusForbidden},
		{name: "viewer", token: mcpViewPAT, code: http.StatusForbidden},
		{name: "read-only token", token: mcpReadPAT, code: http.StatusForbidden},
		{name: "another organization", project: matrixProjectB, code: http.StatusNotFound},
		{name: "not the organization's plan", body: `{"tier":"ENTERPRISE"}`, code: http.StatusConflict, says: "organization is on"},
		{name: "paused", arrange: func(l *mysqlDiskLab) { record(l).Status = "PAUSED" }, code: http.StatusConflict},
		{name: "another operation running", arrange: func(l *mysqlDiskLab) { l.svc.SetOperationClaimer(busyProject{}) }, code: http.StatusConflict},
		{name: "new copies filling", arrange: func(l *mysqlDiskLab) { l.markFilling() }, code: http.StatusConflict, says: "copies are still filling"},
		{name: "no server has room for the size", arrange: func(l *mysqlDiskLab) { l.shrinkServers() }, code: http.StatusConflict, says: "no room to make this change"},
		{name: "no server has room for the disk", arrange: func(l *mysqlDiskLab) { l.placeOnFullServer() }, code: http.StatusConflict, says: "disk"},
		{name: "a storage class that cannot grow", arrange: func(l *mysqlDiskLab) { l.mock.VolumeExpansionError = k8s.ErrVolumeExpansionUnsupported }, code: http.StatusConflict, says: "on this platform"},
		{name: "moving down with a larger disk", body: freeBody, arrange: func(l *mysqlDiskLab) { toFree(l); l.setDisk("60Gi") }, code: http.StatusConflict, says: "plan allows up to"},
		{name: "moving down with more copies", body: freeBody, arrange: func(l *mysqlDiskLab) { toFree(l); three := 3; record(l).Copies = &three }, code: http.StatusConflict, says: "copies"},
		{name: "single host", arrange: func(l *mysqlDiskLab) { record(l).DeploymentMode = domain.ModeDocker }, code: http.StatusBadRequest, says: "Kubernetes"},
		{name: "a time picked for later", body: `{"tier":"STANDARD","at":"` + inAnHour() + `"}`, code: http.StatusConflict, says: "MySQL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMySQLDiskLab(t)
			if !tc.developer {
				lab.asAdmin()
			}
			lab.onFreeSize()
			if tc.arrange != nil {
				tc.arrange(lab)
			}
			token, project, body := cmp.Or(tc.token, mcpDevPAT), cmp.Or(tc.project, matrixProjectA), cmp.Or(tc.body, toStandard)
			before := lab.everything()
			code, got := lab.move(token, project, body)
			if code != tc.code || !strings.Contains(fmt.Sprint(got["error"]), tc.says) {
				t.Errorf("%d %v, want %d with %q", code, got, tc.code, tc.says)
			}
			if after := lab.everything(); after != before {
				t.Errorf("a refused move changed something:\n%s\n%s", before, after)
			}
		})
	}
}

// shrinkServers leaves no server with the memory of the Standard size.
func (l *mysqlDiskLab) shrinkServers() {
	l.mock.Capacity.Nodes = slices.Clone(l.mock.Capacity.Nodes)
	for i := range l.mock.Capacity.Nodes {
		l.mock.Capacity.Nodes[i].AllocatableMemBytes = 1 << 30
	}
}

func (l *mysqlDiskLab) setDisk(size string) {
	l.t.Helper()
	key := "ns-mysql/" + k8s.MySQLClusterName(domain.NewInfraNames(matrixProjectA))
	grown, err := k8s.WithMySQLDisk(l.mock.CRDs[key], size)
	if err != nil {
		l.t.Fatal(err)
	}
	l.mock.CRDs[key] = grown
	l.instances.Items[matrixProjectA].StorageSize = size
}

func inAnHour() string { return time.Now().Add(time.Hour).UTC().Format(time.RFC3339) }
