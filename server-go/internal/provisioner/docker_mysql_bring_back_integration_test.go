//go:build integration

package provisioner

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// noNativeAIO starts mysqld without Linux native AIO: a test machine that already runs many servers is out of
// the kernel's AIO slots (fs.aio-max-nr). Tests only.
type noNativeAIO struct{ *RealDockerClient }

func (n noNativeAIO) CreateContainerSpec(ctx context.Context, spec ContainerSpec) (string, error) {
	if len(spec.Cmd) == 1 {
		spec.Cmd = []string{strings.NewReplacer("mysqld --initialize-insecure", "mysqld --innodb-use-native-aio=0 --initialize-insecure",
			"exec mysqld ", "exec mysqld --innodb-use-native-aio=0 ").Replace(spec.Cmd[0])}
	}
	return n.RealDockerClient.CreateContainerSpec(ctx, spec)
}

// EXC-1288: a paused MySQL project whose container was removed is set up again over its volume, rows and all.
func TestARemovedMySQLContainerIsSetUpAgainOverItsData(t *testing.T) {
	engine := requireDocker(t)
	defer engine.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	projectID := fmt.Sprintf("it-myback-%d", time.Now().UnixNano()%1_000_000)
	p := NewDockerMySQLProvisioner(noNativeAIO{engine})
	tier := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	req := domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.MySQL, DatabaseName: "shop"}
	t.Cleanup(func() { _ = p.Deprovision(context.Background(), MySQLContainerName(projectID), projectID) })
	result, err := p.Provision(ctx, req, tier, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, err := p.run(ctx, result.Namespace, "CREATE TABLE shop.notes (id INT PRIMARY KEY); INSERT INTO shop.notes VALUES (1),(2);"); err != nil {
		t.Fatalf("write rows: %v", err)
	}
	if err := p.Pause(ctx, result.Namespace, projectID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := p.RemoveContainer(ctx, result.Namespace); err != nil {
		t.Fatalf("remove the container: %v", err)
	}

	inst := &domain.DatabaseInstance{ProjectID: projectID, DBType: domain.MySQL,
		MySQLVersion: config.DefaultMySQLVersion(), Namespace: result.Namespace}
	brought, err := p.BringBack(ctx, inst, tier)
	if err != nil || brought != result.Namespace {
		t.Fatalf("BringBack: %q %v", brought, err)
	}
	if err := p.Resume(ctx, brought, projectID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	out, err := p.run(ctx, brought, "SELECT COUNT(*) FROM shop.notes;")
	if err != nil || !strings.Contains(out, "2") {
		t.Fatalf("rows after the bring back: %q %v", out, err)
	}
}
