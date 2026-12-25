package service

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const serverC = "33333333-3333-3333-3333-333333333333"

// purgePods answers what a purge asks each instance. Binlog n starts after transaction n*10,
// so its Previous_gtids is 1-(n*10); executed is how far each instance has applied.
type purgePods struct {
	*fakeMOCOPods
	executed  map[string]int
	down      string
	purged    []string
	uuids     map[string]string
	fileBytes int64
}

var subsetOf = regexp.MustCompile(`GTID_SUBSET\('[^']*:1-(\d+)', '[^']*:1-(\d+)'\)`)

func (p *purgePods) StreamExecInPod(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	return answerWithEndRow(cmd, stdin, stdout, func(statements io.Reader, out io.Writer) error {
		return p.answer(ctx, namespace, pod, container, cmd, statements, out)
	})
}

func (p *purgePods) answer(ctx context.Context, namespace, pod, container string, cmd []string, stdin io.Reader, stdout io.Writer) error {
	if stdin == nil {
		return p.fakeMOCOPods.answer(ctx, namespace, pod, container, cmd, stdin, stdout)
	}
	content, _ := io.ReadAll(stdin)
	input := string(content)
	index := pod[strings.LastIndex(pod, "-")+1:]
	if index == p.down {
		return fmt.Errorf("pod %s is gone", pod)
	}
	switch {
	case input == "SHOW BINARY LOGS;\n" && p.fileBytes > 0:
		for index := 2; index <= p.current; index++ {
			fmt.Fprintf(stdout, "%s\t%d\tNo\n", binlogName(index), p.fileBytes)
		}
		return nil
	case input == mysqlServerSQL:
		_, err := fmt.Fprintln(stdout, p.uuids[index])
		return err
	case strings.Contains(input, "WAIT_FOR_EXECUTED_GTID_SET") && p.uuids != nil:
		_, err := fmt.Fprintf(stdout, "%s\t0\n", p.uuids[index])
		return err
	case strings.HasPrefix(input, "SHOW BINLOG EVENTS IN '"):
		file := input[len("SHOW BINLOG EVENTS IN '"):]
		n, _ := strconv.Atoi(file[len("binlog."):strings.Index(file, "'")])
		_, err := fmt.Fprintf(stdout, "%s\t126\tPrevious_gtids\t1\t197\t%s:1-%d\n", binlogName(n), serverA, n*10)
		return err
	case input == mysqlExecutedSQL:
		_, err := fmt.Fprintf(stdout, "%s:1-%d\n", serverA, p.executed[index])
		return err
	case strings.Contains(input, "GTID_SUBSET"):
		answer := "1"
		for _, pair := range subsetOf.FindAllStringSubmatch(input, -1) {
			have, _ := strconv.Atoi(pair[1])
			limit, _ := strconv.Atoi(pair[2])
			if have > limit {
				answer = "0"
			}
		}
		_, err := fmt.Fprintln(stdout, answer)
		return err
	case strings.HasPrefix(input, "PURGE BINARY LOGS TO '"):
		p.purged = append(p.purged, index+":"+strings.Split(input, "'")[1])
		return nil
	}
	return p.fakeMOCOPods.answer(ctx, namespace, pod, container, cmd, strings.NewReader(input), stdout)
}

// The lab's source (replica 1) holds binlogs 2..9; 4..8 are shipped, 9 is open.
func newPurgeLab(t *testing.T) (*mysqlShipLab, *purgePods) {
	t.Helper()
	lab := newMySQLShipLab(t)
	lab.pods.current = 8
	pods := &purgePods{fakeMOCOPods: lab.pods, executed: map[string]int{"0": 95, "1": 95, "2": 95}}
	lab.adapter.SetPodStreamer(pods)
	lab.ship(t)
	return lab, pods
}

func (lab *mysqlShipLab) purge(t *testing.T) {
	t.Helper()
	if err := lab.adapter.PurgeBinlogs(context.Background(), lab.source); err != nil {
		t.Fatalf("PurgeBinlogs: %v", err)
	}
}

func TestMySQLPurgeRemovesOnlyWhatIsUploadedOnEveryInstance(t *testing.T) {
	lab, pods := newPurgeLab(t)
	lab.purge(t)
	// Shipped: everything before binlog.000009. Each instance keeps the last two files.
	want := "0:binlog.000008,1:binlog.000008,2:binlog.000008"
	if got := strings.Join(pods.purged, ","); got != want {
		t.Fatalf("purged %q, want %q", got, want)
	}
}

func TestMySQLPurgeKeepsWhatALaggingCopyHasNotApplied(t *testing.T) {
	lab, pods := newPurgeLab(t)
	pods.executed["2"] = 55
	lab.purge(t)
	want := "0:binlog.000005,1:binlog.000005,2:binlog.000005"
	if got := strings.Join(pods.purged, ","); got != want {
		t.Fatalf("purged %q, want %q: a copy at transaction 55 still needs binlog.000005", got, want)
	}
}

func TestMySQLPurgeDoesNothingWhileACopyDoesNotAnswer(t *testing.T) {
	lab, pods := newPurgeLab(t)
	pods.down = "2"
	if err := lab.adapter.PurgeBinlogs(context.Background(), lab.source); err == nil {
		t.Fatal("a purge with an unreadable copy reported success")
	}
	if len(pods.purged) != 0 {
		t.Fatalf("purged %v", pods.purged)
	}
}

func TestMySQLPurgeNeedsTheUploadConfirmedInTheStore(t *testing.T) {
	for name, spoil := range map[string]func(*mysqlShipLab){
		"no ship mark":              func(lab *mysqlShipLab) { lab.objects.drop(lab.shipped() + "shipped.json") },
		"a shipped file is missing": func(lab *mysqlShipLab) { lab.objects.drop(lab.shipped() + "binlog.000006.gz") },
		"the stored files were never read back": func(lab *mysqlShipLab) {
			mark := lab.mark(t)
			mark.Checked = ""
			if err := writeMySQLShipMark(context.Background(), lab.store, "", lab.shipped(), mark); err != nil {
				t.Fatal(err)
			}
		},
		"the run's dump is gone": func(lab *mysqlShipLab) {
			lab.objects.drop(strings.Replace(lab.shipped(), "excalibase-binlogs/", "", 1) + "dump.tar")
		},
		"no backup yet": func(lab *mysqlShipLab) {
			unstructured.RemoveNestedField(lab.mock.CRDs[sourceClusterKey].Object, "status", "backup")
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab, pods := newPurgeLab(t)
			spoil(lab)
			lab.purge(t)
			if len(pods.purged) != 0 {
				t.Fatalf("purged %v", pods.purged)
			}
		})
	}
}

func TestMySQLPurgeWithBackupsOffNeedsOnlyTheCopies(t *testing.T) {
	lab, pods := newPurgeLab(t)
	off := false
	lab.source.BackupEnabled = &off
	lab.objects.drop(lab.shipped() + "shipped.json")
	pods.executed["1"] = 75
	lab.purge(t)
	want := "0:binlog.000007,1:binlog.000007,2:binlog.000007"
	if got := strings.Join(pods.purged, ","); got != want {
		t.Fatalf("purged %q, want %q", got, want)
	}
}

func (f *fakeObjectDeleter) drop(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = slices.DeleteFunc(f.keys, func(k string) bool { return k == key })
}

// Uploads stopped long ago: the server wrote on, and nothing past the last upload goes.
func TestMySQLPurgeStopsAtTheLastUploadWhileUploadsAreDown(t *testing.T) {
	lab, pods := newPurgeLab(t)
	lab.pods.current = 40
	pods.executed = map[string]int{"0": 400, "1": 400, "2": 400}
	lab.purge(t)
	want := "0:binlog.000009,1:binlog.000009,2:binlog.000009"
	if got := strings.Join(pods.purged, ","); got != want {
		t.Fatalf("purged %q, want %q: the upload ends before binlog.000009", got, want)
	}
}

// MOCO took the next backup from the same server: what was written after the last upload and
// before that backup still belongs to the previous run.
func (lab *mysqlShipLab) nextBackup() {
	_ = unstructured.SetNestedMap(lab.mock.CRDs[sourceClusterKey].Object, map[string]interface{}{
		"time": "2026-10-11T18:00:00Z", "sourceIndex": int64(1), "sourceUUID": serverB, "binlogFilename": "binlog.000015",
	}, "status", "backup")
	lab.objects.keys = append(lab.objects.keys, strings.Replace(lab.shipped(), "excalibase-binlogs/20261011-120000/", "20261011-180000/", 1)+"dump.tar")
	slices.Sort(lab.objects.keys)
	lab.now = at(18, 5)
	lab.pods.current, lab.pods.gtid = 17, serverA+":1-190"
}

func TestMySQLShipFinishesThePreviousRunAfterTheNextBackup(t *testing.T) {
	lab, pods := newPurgeLab(t)
	lab.nextBackup()
	pods.uuids = map[string]string{"0": serverA, "1": serverB, "2": serverC}
	lab.ship(t)
	if !containsKey(lab.store.remaining(), lab.shipped()+"binlog.000014.gz") {
		t.Fatalf("the files written before the next backup were not uploaded to the previous run: %v", lab.store.remaining())
	}
	if err := lab.adapter.CheckRestoreTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(17, 59))}); err != nil {
		t.Fatalf("the moment before the next backup was refused: %v", err)
	}
}

func TestMySQLPurgeWaitsForThePreviousRunsTail(t *testing.T) {
	lab, pods := newPurgeLab(t)
	lab.nextBackup()
	pods.uuids = map[string]string{"0": serverA, "1": serverB, "2": serverC}
	pods.executed = map[string]int{"0": 190, "1": 190, "2": 190}
	lab.pods.failOn = "/var/lib/mysql/data/binlog.000009"
	if err := lab.adapter.ShipBinlogs(context.Background(), lab.source); err == nil {
		t.Fatal("a tail that could not be read was reported shipped")
	}
	lab.purge(t)
	if len(pods.purged) != 0 {
		t.Fatalf("purged %v while the previous run ends before the next backup", pods.purged)
	}
	lab.pods.failOn = ""
	lab.ship(t)
	lab.purge(t)
	if len(pods.purged) == 0 {
		t.Fatal("nothing was purged once the tail was uploaded")
	}
}

// The server the previous run was uploading from no longer exists: its tail cannot be had.
func TestMySQLPurgeDoesNotWaitForAServerThatIsGone(t *testing.T) {
	lab, pods := newPurgeLab(t)
	lab.nextBackup()
	mark := lab.mock.CRDs[sourceClusterKey]
	_ = unstructured.SetNestedField(mark.Object, serverC, "status", "backup", "sourceUUID")
	lab.pods.source = serverC
	pods.uuids = map[string]string{"0": serverA, "1": serverC, "2": serverA}
	pods.executed = map[string]int{"0": 190, "1": 190, "2": 190}
	lab.ship(t)
	lab.purge(t)
	if len(pods.purged) == 0 {
		t.Fatal("a lost server's tail blocks the purge for good")
	}
}
