package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"io"
	"log"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/excalibase/provisioning-poc/internal/mysqlbinlog"
)

// A replay sends each changed statement to the server whole, so one large
// change can take a restored server past its memory (EXC-1289). Before
// anything is touched, the statements a restore would replay are measured and
// compared with what the target server can hold. A replay also ends at the first
// event that bears its stop time, so a log whose times are out of order can end
// one early: a restore to a time is refused when changes before that time could
// not all be replayed.

const (
	// Measured on 8.4.10, rows of 1000 bytes: a replay adds about 11 MiB for each MiB of one statement's rows.
	// With the 128 MiB pool a 1 GiB server idles at 535 MiB, passed 35 MB three times and died at 45; with a
	// full 2.8 GiB pool a 4 GiB server idles at 3.6 GiB, passed 19 MB and died at 38.
	// A small plan keeps 512 MiB beside its pool for the server, and 16 bytes for each byte replayed.
	replayMemoryBesidesSmallPool = 512 << 20
	replayMemoryPerByte          = 16
	// A plan with MOCO's 70% pool has less to spare than the pool leaves on paper: it keeps 640 MiB and 40 bytes.
	replayMemoryBesidesPool   = 640 << 20
	replayMemoryPerByteBeside = 40
	// replayLeastMemory is what a pooled plan is given where its pool leaves less.
	replayLeastMemory = 256 << 20
	// replayLargestStatement is what MOCO's restore job (2 GiB, about 2.4 times the statement) and one packet of
	// base64 text (1 GiB) can carry, whatever memory the server has.
	replayLargestStatement = 500 << 20
	// replayNoted is the smallest statement worth recording: below every limit.
	replayNoted = 4 << 20
	// replayRecordDir holds the records of measured logs, apart from the logs:
	// shipping and purging take what a log directory lists to be logs.
	replayRecordDir    = "replay-measures"
	replayRecordSuffix = ".largest.json"
	replayRecordBytes  = 4 << 20
	// replayRecordVersion is what a record holds: raise it with any change, and every log is measured once more.
	replayRecordVersion = 1
)

// mysqlReplayLimit is the largest statement, in bytes of its rows, a server with memory can replay beside the
// buffer pool its plan gives it.
func mysqlReplayLimit(memory string) (int64, error) {
	quantity, err := resource.ParseQuantity(memory)
	if err != nil {
		return 0, fmt.Errorf("server memory %q: %w", memory, err)
	}
	pool, err := k8s.MySQLPlanPool(quantity)
	if err != nil {
		return 0, err
	}
	beside, perByte, least := int64(replayMemoryBesidesSmallPool), int64(replayMemoryPerByte), int64(0)
	// MOCO's pool takes most of the memory; the small one an eighth at most.
	if pool > quantity.Value()/2 {
		beside, perByte, least = replayMemoryBesidesPool, replayMemoryPerByteBeside, replayLeastMemory
	}
	return min(max(quantity.Value()-pool-beside, least)/perByte, replayLargestStatement), nil
}

// replayStatement is one statement large enough to record.
type replayStatement struct {
	Bytes     int64     `json:"bytes"`
	At        time.Time `json:"at"`
	Committed time.Time `json:"committed"`
}

// replayRecord is what was measured in the object of Size bytes.
type replayRecord struct {
	Version int               `json:"version"`
	Size    int64             `json:"size"`
	Large   []replayStatement `json:"large"`
	Order   mysqlbinlog.Order `json:"order"`
}

// scan measures one unpacked binlog into the record.
func (r *replayRecord) scan(binlog io.Reader) error {
	return mysqlbinlog.Scan(binlog, r.note, &r.Order)
}

func (r *replayRecord) note(s mysqlbinlog.Statement) {
	if s.Bytes >= replayNoted {
		r.Large = append(r.Large, replayStatement(s))
	}
}

// shippedRecordKey is where the record of a shipped binlog's key is kept.
func shippedRecordKey(key string) string {
	return strings.Replace(key, "/"+mysqlShippedDir+"/", "/"+replayRecordDir+"/", 1) + replayRecordSuffix
}

// scanArchive measures the logs of MOCO's archive. They lie in it in any order; a replay takes them by number.
func (r *replayRecord) scanArchive(body io.Reader) error {
	orders := map[int]mysqlbinlog.Order{}
	err := scanBinlogArchive(body, func(file string, binlog io.Reader) error {
		number, err := binlogIndex(file)
		if err != nil {
			return err
		}
		if _, twice := orders[number]; twice {
			return fmt.Errorf("the archive holds log %d twice", number)
		}
		var order mysqlbinlog.Order
		err = mysqlbinlog.Scan(binlog, r.note, &order)
		orders[number] = order
		return err
	})
	for _, number := range slices.Sorted(maps.Keys(orders)) {
		r.Order.Append(orders[number])
	}
	return err
}

// scanReplayRecord measures one unpacked binlog.
func scanReplayRecord(binlog io.Reader) (replayRecord, error) {
	var record replayRecord
	err := record.scan(binlog)
	return record, err
}

// replaySource is one stored object a replay reads and where its record is kept.
type replaySource struct {
	key    string
	size   int64
	record string
	// archive is MOCO's zstd tar of binlogs; otherwise one gzipped binlog.
	archive bool
}

// replayStore reads the logs and keeps what was measured.
type replayStore interface {
	Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error)
	Download(ctx context.Context, bucket, key string) (io.ReadCloser, error)
}

// replayRange is what one restore replays: the statements of sources committed
// from since on, up to stopAt. A zero since is all of them.
type replayRange struct {
	sources []replaySource
	since   time.Time
	stopAt  time.Time
	// backup is the one the replay starts from.
	backup backupSpan
	// judgedAgain is whether sources hold changes of the backup that the replay to come will not read, and what it
	// will read is checked before anything is removed.
	judgedAgain bool
}

// dumpClockSlack is how far the server's commit clock may differ from the
// platform's time of a backup.
const dumpClockSlack = 5 * time.Second

// heldByDumpAt is the time before which a commit is surely in the dump of the
// backup taken at when.
func heldByDumpAt(when time.Time) time.Time { return when.Add(-dumpClockSlack) }

// sends is whether the replay hands statement to the server.
func (r replayRange) sends(statement replayStatement) bool {
	return statement.At.Before(r.stopAt) && !statement.Committed.Before(r.since)
}

// measuredRecords is the record of each of the sources.
func measuredRecords(ctx context.Context, store replayStore, bucket string, sources []replaySource) ([]replayRecord, error) {
	records := make([]replayRecord, 0, len(sources))
	for _, source := range sources {
		record, err := measuredRecord(ctx, store, bucket, source)
		if err != nil {
			return nil, fmt.Errorf("measure %s: %w", source.key, err)
		}
		records = append(records, record)
	}
	return records, nil
}

// firstOversized is the earliest statement over limit that the replay sends,
// nil when there is none.
func firstOversized(records []replayRecord, replay replayRange, limit int64) *replayStatement {
	var first *replayStatement
	for _, record := range records {
		for _, statement := range record.Large {
			if statement.Bytes > limit && replay.sends(statement) && (first == nil || statement.At.Before(first.At)) {
				found := statement
				first = &found
			}
		}
	}
	return first
}

// lostPoints is the points around the one replay goes to that would each leave out a change committed before
// them, false when that one leaves out none.
func lostPoints(records []replayRecord, replay replayRange) (mysqlbinlog.Gap, bool) {
	var order mysqlbinlog.Order
	for _, record := range records {
		order.Append(record.Order)
	}
	gap, lost := order.Around(replay.stopAt)
	// Only a change made about when the backup was taken, or before, can be one the backup holds.
	if replay.judgedAgain && gap.From.Before(replay.backup.began.Add(dumpClockSlack)) {
		return gap, false
	}
	return gap, lost
}

// offerOf is the point of replay when that can be offered: every change up to it can be replayed.
func offerOf(ctx context.Context, store replayStore, bucket string, replay replayRange, limit int64) offeredTime {
	offer := replay.backup.offer(replay.stopAt)
	if offer == "" {
		return ""
	}
	// No later look is counted on.
	replay.judgedAgain = false
	records, err := measuredRecords(ctx, store, bucket, replay.sources)
	if err != nil {
		return ""
	}
	if _, lost := lostPoints(records, replay); lost || firstOversized(records, replay, limit) != nil {
		return ""
	}
	return offer
}

// measuredRecord is the source's kept record, or the source read and measured.
func measuredRecord(ctx context.Context, store replayStore, bucket string, source replaySource) (replayRecord, error) {
	if kept, ok := keptRecord(ctx, store, bucket, source); ok {
		return kept, nil
	}
	record := replayRecord{Size: source.size}
	body, err := store.Download(ctx, bucket, source.key)
	if err != nil {
		return record, err
	}
	defer body.Close()
	if source.archive {
		err = record.scanArchive(body)
	} else {
		err = scanGzippedBinlog(body, record.scan)
	}
	if err != nil {
		return record, err
	}
	keepRecord(ctx, store, bucket, source.record, record)
	return record, nil
}

// keptRecord is the source's record, when one was kept for the object as it is now.
func keptRecord(ctx context.Context, store replayStore, bucket string, source replaySource) (replayRecord, bool) {
	body, err := store.Download(ctx, bucket, source.record)
	if err != nil {
		return replayRecord{}, false
	}
	defer body.Close()
	var kept replayRecord
	err = json.NewDecoder(io.LimitReader(body, replayRecordBytes)).Decode(&kept)
	return kept, err == nil && kept.Version == replayRecordVersion && kept.Size == source.size && source.size > 0
}

// keepRecord saves the measure; without it the log is only read again.
func keepRecord(ctx context.Context, store replayStore, bucket, key string, record replayRecord) {
	record.Version = replayRecordVersion
	body, err := json.Marshal(record)
	if err == nil {
		_, err = store.Upload(ctx, bucket, key, bytes.NewReader(body))
	}
	if err != nil {
		log.Printf("keep the measure %s: %v", key, err)
	}
}

func scanGzippedBinlog(body io.Reader, scan func(io.Reader) error) error {
	unpacked, err := gzip.NewReader(body)
	if err != nil {
		return err
	}
	return scan(unpacked)
}

func scanBinlogArchive(body io.Reader, scan func(file string, binlog io.Reader) error) error {
	unpacked, err := zstd.NewReader(body, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer unpacked.Close()
	archive := tar.NewReader(unpacked)
	logs := 0
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) && logs == 0 {
			return errors.New("the archive holds no binary log this platform knows")
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		file := path.Base(header.Name)
		if header.Typeflag != tar.TypeReg || !strings.HasPrefix(file, binlogBase) || file == binlogBase+"index" {
			continue
		}
		if err := scan(file, archive); err != nil {
			return fmt.Errorf(whatFailedFormat, header.Name, err)
		}
		logs++
	}
}

// replayRefusal is the customer's refusal: what is too large and what can be
// restored instead. moment and backup are empty when there is none.
func replayRefusal(big replayStatement, limit int64, moment offeredTime, backup string) error {
	ways := []string{}
	if moment != "" {
		ways = append(ways, "to "+string(moment)+", just before that change")
	}
	if backup != "" {
		ways = append(ways, "to backup "+backup+", the first one that already holds it")
	}
	if len(ways) == 0 {
		ways = append(ways, "to an earlier backup")
	}
	const megabyte = 1 << 20
	return &RestoreTargetError{fmt.Sprintf("this restore would have to replay a single change of %d MB, and this database's server can replay %d MB at most, "+
		"so the restore was not started and nothing was changed. You can restore %s. Restoring exactly a backup is never limited this way.",
		(big.Bytes+megabyte-1)/megabyte, limit/megabyte, strings.Join(ways, ", or "))}
}

// lostChangesRefusal is the customer's refusal of a point inside gap. It names only times from base, the backup
// the replay starts from, on that offered says can be restored. The API cuts an error at 200 bytes.
func lostChangesRefusal(gap mysqlbinlog.Gap, base time.Time, offered func(time.Time) offeredTime) error {
	ways := []string{}
	for _, moment := range []time.Time{gap.From, gap.Until.Add(time.Second)} {
		if moment.Before(base) {
			continue
		}
		if offer := offered(moment); offer != "" {
			ways = append(ways, string(offer))
		}
	}
	times := ""
	if len(ways) > 0 {
		times = "to " + strings.Join(ways, " or ") + ", "
	}
	return &RestoreTargetError{"Some changes made before that time would be missing, so nothing was changed. You can restore " +
		times + "exactly a backup, or take a backup now and restore that."}
}

// replayUnchecked refuses a restore whose change log could not be measured.
func replayUnchecked(cause error) error {
	log.Printf("restore: the change log could not be measured: %v", cause)
	return &RestoreTargetError{"the changes this restore would replay could not be checked, so it was not started and nothing was changed; " +
		"try again, or restore exactly a backup"}
}
