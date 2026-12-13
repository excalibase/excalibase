package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func heldDocumentDBInstance(mode domain.DeploymentMode) *domain.DatabaseInstance {
	inst := heldTestInstance(mode)
	inst.DocumentDB = true
	return inst
}

// pg_dump leaves out DocumentDB's collection catalog, so its held backup is the whole server's physical copy.
func TestAHeldBackupOfADocumentDBDatabaseIsOnePhysicalCopyOfTheServer(t *testing.T) {
	for _, mode := range heldModes {
		t.Run(string(mode), func(t *testing.T) {
			f := newHeldFixture(t, true)
			if err := f.writer.Write(context.Background(), heldDocumentDBInstance(mode)); err != nil {
				t.Fatal(err)
			}
			record := f.records.only(t)
			wantKey := "database/" + heldTestContainer + "/" + heldTestDatabase + "/" + record.start.ID + ".tar.gz"
			if record.status != "COMPLETED" || f.uploader.key != wantKey || string(f.uploader.body) != heldTestDump {
				t.Fatalf("uploaded %s %q: %+v", f.uploader.key, f.uploader.body, record)
			}
			if record.start.Type != HeldBackupTypeBaseBackup || record.start.Location != "s3://"+heldTestBucket+"/"+wantKey {
				t.Fatalf("the record names a base backup object: %+v", record.start)
			}
			requirePhysicalCopyCommand(t, f.streamer(mode).commands[0])
		})
	}
}

func requirePhysicalCopyCommand(t *testing.T, cmd []string) {
	t.Helper()
	words := heldScriptWords(t, cmd)
	for _, option := range []string{"-Ft", "-z", "-Xfetch", "-D-", "-w"} {
		if !slices.Contains(words, option) {
			t.Fatalf("pg_basebackup runs with %s: %q", option, cmd)
		}
	}
	if slices.Contains(cmd, "pg_dump") || slices.Contains(cmd, "--format=custom") {
		t.Fatalf("never a logical dump of a DocumentDB server: %q", cmd)
	}
}

func TestADocumentDBCopyOnKubernetesLogsInAsTheReplicationRoleByCertificateAndOnASingleHostOverTheSocket(t *testing.T) {
	k := newHeldFixture(t, true)
	if err := k.writer.Write(context.Background(), heldDocumentDBInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	conninfo := strings.Join(k.k8s.commands[0], " ")
	for _, part := range []string{"user=streaming_replica", "sslmode=verify-ca", "sslcert=/controller/certificates/streaming_replica.crt",
		"sslkey=/controller/certificates/streaming_replica.key", "sslrootcert=/controller/certificates/server-ca.crt", "host=localhost"} {
		if !strings.Contains(conninfo, part) {
			t.Fatalf("the pod login carries %s: %s", part, conninfo)
		}
	}
	d := newHeldFixture(t, true)
	if err := d.writer.Write(context.Background(), heldDocumentDBInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	cmd := strings.Join(d.docker.commands[0], " ")
	if !strings.Contains(cmd, "host=/var/run/postgresql") || !strings.Contains(cmd, "user=postgres") || strings.Contains(cmd, "streaming_replica") {
		t.Fatalf("the single host logs in over the socket: %s", cmd)
	}
}

func TestAPhysicalCopyThatFailsIsRecordedFailedWithNoObject(t *testing.T) {
	for _, mode := range heldModes {
		for name, reported := range map[string]error{"exit reported": errors.New("command terminated with exit code 1"), "exit lost": nil} {
			t.Run(string(mode)+" "+name, func(t *testing.T) {
				f := newHeldFixture(t, true)
				f.streamer(mode).exitCode, f.streamer(mode).err = 1, reported
				if err := f.writer.Write(context.Background(), heldDocumentDBInstance(mode)); err != nil {
					t.Fatal(err)
				}
				f.failedWithNoObject(t, "pg_basebackup")
			})
		}
	}
}

func TestAPhysicalCopyCutShortOrOverTheCapIsNeverCompleted(t *testing.T) {
	for _, mode := range heldModes {
		cut := newHeldFixture(t, true)
		cut.streamer(mode).cut = heldMarkBytes + 3
		if err := cut.writer.Write(context.Background(), heldDocumentDBInstance(mode)); err != nil {
			t.Fatal(err)
		}
		cut.failedWithNoObject(t, "incomplete")
		big := newHeldFixture(t, true)
		big.writer.SetMaxBytes(4)
		if err := big.writer.Write(context.Background(), heldDocumentDBInstance(mode)); err != nil {
			t.Fatal(err)
		}
		big.failedWithNoObject(t, "size cap")
	}
}

// A DocumentDB database is copied whatever its database is called: the copy is the server, not one database.
func TestADocumentDBCopyKeepsTheScriptConstantAndTakesNoNameFromTheDatabase(t *testing.T) {
	f := newHeldFixture(t, true)
	inst := heldDocumentDBInstance(domain.ModeK8s)
	inst.DatabaseName = "app'; rm -rf / #"
	for range 2 {
		if err := f.writer.Write(context.Background(), inst); err != nil {
			t.Fatal(err)
		}
	}
	first, second := f.k8s.commands[0], f.k8s.commands[1]
	if strings.ReplaceAll(first[2], heldShellMark(first), "M") != strings.ReplaceAll(second[2], heldShellMark(second), "M") || strings.Contains(strings.Join(first, " "), "rm -rf") || heldShellMark(first) == heldShellMark(second) {
		t.Fatalf("a constant script with a fresh mark and no database name: %q %q", first, second)
	}
}

func runHeldBaseBackupScript(t *testing.T, exitCode string) (string, error) {
	t.Helper()
	bin := t.TempDir()
	fake := "#!/bin/sh\necho tarbytes\nexit " + exitCode + "\n"
	if err := os.WriteFile(filepath.Join(bin, "pg_basebackup"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	argv := heldShellCommand("sh", "", "MARK", nil, []string{"-Ft"}, heldBaseBackupBody)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.Output()
	return string(out), err
}

func TestTheBaseBackupScriptPrintsTheMarkOnlyAfterPgBasebackupExitsZero(t *testing.T) {
	if out, err := runHeldBaseBackupScript(t, "0"); err != nil || !strings.HasSuffix(out, "MARK") {
		t.Fatalf("a whole copy ends with the mark: %q %v", out, err)
	}
	if out, err := runHeldBaseBackupScript(t, "1"); err == nil || strings.Contains(out, "MARK") {
		t.Fatalf("a failed copy prints no mark: %q %v", out, err)
	}
}

func TestAPostgresDatabaseKeepsItsLogicalDump(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if f.records.only(t).start.Type != HeldBackupTypePgDump {
		t.Fatal("a plain Postgres database stays a pg_dump")
	}
}
