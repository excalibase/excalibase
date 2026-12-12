package service

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

func heldMySQLInstance(mode domain.DeploymentMode) *domain.DatabaseInstance {
	inst := heldTestInstance(mode)
	inst.DBType = domain.MySQL
	return inst
}

func TestAHeldBackupOfAMySQLDatabaseIsOneGzippedMysqldump(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldMySQLInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	wantKey := "database/" + heldTestContainer + "/" + heldTestDatabase + "/" + record.start.ID + ".sql.gz"
	if record.status != "COMPLETED" || f.uploader.key != wantKey || string(f.uploader.body) != heldTestDump {
		t.Fatalf("uploaded %s %q: %+v", f.uploader.key, f.uploader.body, record)
	}
	if record.start.Type != HeldBackupTypeMySQLDump || record.start.Location != "s3://"+heldTestBucket+"/"+wantKey {
		t.Fatalf("the record names a mysqldump object: %+v", record.start)
	}
	cmd := f.k8s.commands[0]
	for _, option := range []string{"--single-transaction", "--routines", "--events", "--triggers", "--hex-blob", "--set-gtid-purged=OFF",
		"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile} {
		if !slices.Contains(cmd, option) {
			t.Fatalf("mysqldump runs with %s: %q", option, cmd)
		}
	}
	if !slices.Equal(cmd[len(cmd)-2:], []string{"--", "appdb"}) || slices.Contains(cmd, "--databases") {
		t.Fatalf("one database, named after the end of the options, restorable under any name: %q", cmd)
	}
	if !strings.Contains(cmd[2], "pipefail") || !strings.Contains(cmd[2], "gzip") {
		t.Fatalf("a failed mysqldump fails the pipe into gzip: %q", cmd[2])
	}
}

func TestAHeldMySQLDumpOnASingleHostLogsInAsRootOverTheSocket(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldMySQLInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	cmd := f.docker.commands[0]
	if !slices.Contains(cmd, "--socket="+provisioner.MySQLSocket) || !slices.Contains(cmd, "-uroot") ||
		slices.ContainsFunc(cmd, func(arg string) bool { return strings.HasPrefix(arg, "--defaults-extra-file") }) {
		t.Fatalf("root over the socket, no login file: %q", cmd)
	}
	if f.records.only(t).status != "COMPLETED" {
		t.Fatal("the dump completes")
	}
}

func TestAMysqldumpThatFailsIsRecordedFailedWithNoObject(t *testing.T) {
	for _, mode := range heldModes {
		for name, reported := range map[string]error{"exit reported": errors.New("command terminated with exit code 2"), "exit lost": nil} {
			t.Run(string(mode)+" "+name, func(t *testing.T) {
				f := newHeldFixture(t, true)
				f.streamer(mode).exitCode, f.streamer(mode).err = 2, reported
				if err := f.writer.Write(context.Background(), heldMySQLInstance(mode)); err != nil {
					t.Fatal(err)
				}
				f.failedWithNoObject(t, "mysqldump")
			})
		}
	}
}

func TestAMySQLDumpCommandKeepsTheScriptConstant(t *testing.T) {
	f := newHeldFixture(t, true)
	inst := heldMySQLInstance(domain.ModeK8s)
	inst.DatabaseName = "--all-databases; rm -rf /"
	for range 2 {
		if err := f.writer.Write(context.Background(), inst); err != nil {
			t.Fatal(err)
		}
	}
	first, second := f.k8s.commands[0], f.k8s.commands[1]
	if first[2] != second[2] || strings.Contains(first[2], "rm -rf") || heldShellMark(first) == heldShellMark(second) {
		t.Fatalf("a constant script with a fresh mark: %q %q", first, second)
	}
	if first[len(first)-1] != inst.DatabaseName || first[len(first)-2] != "--" {
		t.Fatalf("the name is one argument after the options end: %q", first)
	}
}

// recordingPods records where a dump runs.
type recordingPods struct {
	*k8s.MockClient
	pod, container string
}

func (r *recordingPods) StreamExecInPod(_ context.Context, _, pod, container string, _ []string, _ io.Reader, out io.Writer) error {
	r.pod, r.container = pod, container
	_, err := io.WriteString(out, "dump")
	return err
}

func TestAPodDumpRunsInTheMOCOPrimaryForMySQLAndThePostgresPrimaryOtherwise(t *testing.T) {
	mysqlInst := heldMySQLInstance(domain.ModeK8s)
	mysqlInst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods := &recordingPods{MockClient: k8s.NewMockClient()}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{"status": map[string]interface{}{"currentPrimaryIndex": int64(2)}}}
	cluster.SetName(k8s.MySQLClusterName(mysqlInst.Infra))
	pods.CRDs[mysqlInst.Namespace+"/"+cluster.GetName()] = cluster
	streamer := NewPodDumpStreamer(pods)
	if err := streamer.StreamDump(context.Background(), mysqlInst, []string{"x"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if pods.pod != "moco-"+cluster.GetName()+"-2" || pods.container != provisioner.MOCOMySQLContainer {
		t.Fatalf("MySQL dumps in %s/%s", pods.pod, pods.container)
	}
	pgInst := heldTestInstance(domain.ModeK8s)
	pgInst.Infra = domain.NewInfraNames(heldTestDatabase)
	if err := streamer.StreamDump(context.Background(), pgInst, []string{"x"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if pods.pod != pgInst.Infra.PostgresPrimaryPod() || pods.container != defaultPostgresSuperuser {
		t.Fatalf("Postgres dumps in %s/%s", pods.pod, pods.container)
	}
}

func TestAMySQLPodDumpWithNoClusterFails(t *testing.T) {
	inst := heldMySQLInstance(domain.ModeK8s)
	inst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods := &recordingPods{MockClient: k8s.NewMockClient()}
	if err := NewPodDumpStreamer(pods).StreamDump(context.Background(), inst, []string{"x"}, io.Discard); err == nil || pods.pod != "" {
		t.Fatalf("no cluster, no dump: %v in %q", err, pods.pod)
	}
}
