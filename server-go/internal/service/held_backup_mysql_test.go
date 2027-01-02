package service

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
	cmd := heldScriptWords(t, f.k8s.commands[0])
	for _, option := range []string{"--single-transaction", "--routines", "--events", "--triggers", "--hex-blob", "--set-gtid-purged=OFF",
		"--defaults-extra-file=" + provisioner.MOCOAdminDefaultsFile} {
		if !slices.Contains(cmd, option) {
			t.Fatalf("mysqldump runs with %s: %q", option, cmd)
		}
	}
	if !slices.Equal(cmd[len(cmd)-2:], []string{"--", "appdb"}) || slices.Contains(cmd, "--databases") {
		t.Fatalf("one database, named after the end of the options, restorable under any name: %q", cmd)
	}
	script := f.k8s.commands[0][2]
	if !strings.Contains(script, "pipefail") || !strings.Contains(script, "gzip") {
		t.Fatalf("a failed mysqldump fails the pipe into gzip: %q", script)
	}
}

func TestAHeldMySQLDumpOnASingleHostLogsInAsRootOverTheSocket(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldMySQLInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	cmd := heldScriptWords(t, f.docker.commands[0])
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
	if strings.ReplaceAll(first[2], heldShellMark(first), "M") != strings.ReplaceAll(second[2], heldShellMark(second), "M") ||
		heldShellMark(first) == "" || heldShellMark(first) == heldShellMark(second) {
		t.Fatalf("a constant script with a fresh mark: %q %q", first, second)
	}
	words := heldScriptWords(t, first)
	if words[len(words)-1] != inst.DatabaseName || words[len(words)-2] != "--" {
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
	if err := streamer.StreamDump(context.Background(), mysqlInst, []string{"psql"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if pods.pod != "moco-"+cluster.GetName()+"-2" || pods.container != provisioner.MOCOMySQLContainer {
		t.Fatalf("MySQL dumps in %s/%s", pods.pod, pods.container)
	}
	pgInst := heldTestInstance(domain.ModeK8s)
	pgInst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods.CRDs[pgInst.Namespace+"/"+pgInst.Infra.PostgresCluster()] = postgresClusterReporting(pgInst, "")
	if err := streamer.StreamDump(context.Background(), pgInst, []string{"psql"}, io.Discard); err == nil {
		t.Fatal("a Postgres cluster that reports no primary is never guessed")
	}
	pods.CRDs[pgInst.Namespace+"/"+pgInst.Infra.PostgresCluster()] = postgresClusterReporting(pgInst, pgInst.Infra.PostgresPod(3))
	if err := streamer.StreamDump(context.Background(), pgInst, []string{"psql"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if pods.pod != pgInst.Infra.PostgresPod(3) || pods.container != defaultPostgresSuperuser {
		t.Fatalf("Postgres dumps in the reported primary, not the first pod: %s/%s", pods.pod, pods.container)
	}
}

func postgresClusterReporting(inst *domain.DatabaseInstance, primary string) *unstructured.Unstructured {
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{"status": map[string]interface{}{"currentPrimary": primary}}}
	cluster.SetName(inst.Infra.PostgresCluster())
	return cluster
}

func TestAPostgresPodDumpWithNoClusterOrNoInfraNamesFailsWithoutRunning(t *testing.T) {
	pods := &recordingPods{MockClient: k8s.NewMockClient()}
	withNames := heldTestInstance(domain.ModeK8s)
	withNames.Infra = domain.NewInfraNames(heldTestDatabase)
	noNames := heldTestInstance(domain.ModeK8s)
	noNames.Infra = domain.InfraNames{}
	for name, inst := range map[string]*domain.DatabaseInstance{"no cluster": withNames, "no infra names": noNames} {
		if err := NewPodDumpStreamer(pods).StreamDump(context.Background(), inst, []string{"psql"}, io.Discard); err == nil || pods.pod != "" {
			t.Fatalf("%s: no dump: %v in %q", name, err, pods.pod)
		} else if errors.Is(err, domain.ErrInfraNamesMissing) != (name == "no infra names") {
			t.Fatalf("%s: refused for another reason: %v", name, err)
		}
	}
}

func TestAMySQLPodDumpWithNoClusterFails(t *testing.T) {
	inst := heldMySQLInstance(domain.ModeK8s)
	inst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods := &recordingPods{MockClient: k8s.NewMockClient()}
	if err := NewPodDumpStreamer(pods).StreamDump(context.Background(), inst, []string{"psql"}, io.Discard); err == nil || pods.pod != "" {
		t.Fatalf("no cluster, no dump: %v in %q", err, pods.pod)
	}
}

func TestAMySQLPodDumpWhereMOCOReportsNoPrimaryFails(t *testing.T) {
	inst := heldMySQLInstance(domain.ModeK8s)
	inst.Infra = domain.NewInfraNames(heldTestDatabase)
	pods := &recordingPods{MockClient: k8s.NewMockClient()}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{}}
	cluster.SetName(k8s.MySQLClusterName(inst.Infra))
	pods.CRDs[inst.Namespace+"/"+cluster.GetName()] = cluster
	if err := NewPodDumpStreamer(pods).StreamDump(context.Background(), inst, []string{"psql"}, io.Discard); err == nil || pods.pod != "" {
		t.Fatalf("no reported primary, no dump: %v in %q", err, pods.pod)
	}
}

// runHeldMySQLScript runs the real script with a fake mysql that answers the writable check with `readOnly`.
func runHeldMySQLScript(t *testing.T, readOnly string) (stdout string, dumped bool, err error) {
	t.Helper()
	bin := t.TempDir()
	marker := filepath.Join(bin, "dumped")
	fakes := map[string]string{
		"mysql":     "#!/bin/sh\ncase \"$*\" in *super_read_only*) echo \"" + readOnly + "\" ;; esac\n",
		"mysqldump": "#!/bin/sh\ntouch " + marker + "\necho dump\n",
	}
	for name, body := range fakes {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	argv := heldShellCommand("bash", "set -o pipefail; "+mysqlDumpShell, "MARK", []string{"logins=2"}, []string{"--socket=/s", "-uroot", "--", "appdb"}, heldMySQLDumpBody)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.Output()
	_, statErr := os.Stat(marker)
	return string(out), statErr == nil, err
}

func TestTheHeldMySQLDumpScriptRefusesAServerThatIsNotWritable(t *testing.T) {
	out, dumped, err := runHeldMySQLScript(t, "0")
	if err != nil || !dumped || !strings.HasSuffix(out, "MARK") {
		t.Fatalf("a writable primary dumps and prints the mark: %q dumped=%v %v", out, dumped, err)
	}
	for _, readOnly := range []string{"1", ""} {
		out, dumped, err = runHeldMySQLScript(t, readOnly)
		if err == nil || dumped || strings.Contains(out, "MARK") {
			t.Fatalf("super_read_only %q must refuse before the dump and print no mark: %q dumped=%v %v", readOnly, out, dumped, err)
		}
	}
}
