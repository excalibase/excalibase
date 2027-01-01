package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

var runInKey = regexp.MustCompile(`/(\d{8}-\d{6})[-/]`)

// storeDate is what dated says of key, and without it the time of the run the key belongs to.
func storeDate(dated func(key string) time.Time, key string) time.Time {
	if dated != nil {
		return dated(key)
	}
	return runOfKey(key)
}

func runOfKey(key string) time.Time {
	run := runInKey.FindStringSubmatch(key)
	if run == nil {
		return time.Time{}
	}
	when, _ := time.Parse(k8s.MOCOBackupTimeFormat, run[1])
	return when
}

func storeDates(dated []func(key string) time.Time) func(key string) time.Time {
	if len(dated) == 0 {
		return nil
	}
	return dated[0]
}

// backupsStored has the store date the object that ends a backup, and only that one, so long after its run.
func backupsStored(later time.Duration) func(key string) time.Time {
	return func(key string) time.Time {
		if file := path.Base(key); file == k8s.MOCODumpFile || file == hostMySQLManifestFile {
			return runOfKey(key).Add(later)
		}
		return runOfKey(key)
	}
}

func undated(string) time.Time { return time.Time{} }

func TestBackupSpanOffersATimeOnlyWhenItIsSure(t *testing.T) {
	const s = time.Second
	began := at(6, 0)
	for name, tc := range map[string]struct {
		stored time.Time
		moment time.Time
		sure   bool
	}{
		"well after":                        {began.Add(time.Minute), began.Add(2 * time.Minute), true},
		"just past what clocks may differ":  {began.Add(time.Minute), began.Add(time.Minute + storeClockSlack + s), true},
		"within what clocks may differ":     {began.Add(time.Minute), began.Add(time.Minute + storeClockSlack), false},
		"before the store's date":           {began.Add(time.Minute), began.Add(30 * s), false},
		"stored in the second it began":     {began, began.Add(time.Minute), true},
		"no date":                           {time.Time{}, began.Add(15*time.Minute - s), false},
		"dated before it began":             {began.Add(-storeClockSlack - s), began.Add(15*time.Minute - s), false},
		"dated by a store slightly behind":  {began.Add(-s), began.Add(storeClockSlack + s), true},
		"the same, within what may differ":  {began.Add(-s), began.Add(storeClockSlack), false},
		"a copy the store dates much later": {began.Add(24 * time.Hour), began.Add(15*time.Minute - s), false},
	} {
		want := offeredTime("")
		if tc.sure {
			want = offeredTime(tc.moment.Format(time.RFC3339))
		}
		if offer := (backupSpan{began: began, stored: tc.stored}).offer(tc.moment); offer != want {
			t.Errorf("%s: %q, want %q", name, offer, want)
		}
	}
	if offer := (backupSpan{}).offer(began); offer != "" {
		t.Errorf("without a backup: %q", offer)
	}
}

// Whatever a restore is refused for, a time it offers is surely after all its backup holds, and is accepted when it
// is asked for. What is left without a time still says what can be restored, and exactly the backup always can.
func TestMySQLRefusalsOfferOnlyTimesSurelyAfterTheBackup(t *testing.T) {
	const m, s = time.Minute, time.Second
	lost := []loggedChange{{bears: 20 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}}
	honest := []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}}
	big := []loggedChange{{bears: 10 * m, made: 10 * m, size: 25*mib - 19}, {bears: 11 * m, made: 11 * m}}
	for name, tc := range map[string]struct {
		dated     func(key string) time.Time
		lost, big []time.Duration
		unsure    bool
	}{
		"stored at once":                    {dated: backupsStored(0), lost: []time.Duration{10 * m, 20*m + s}, big: []time.Duration{10 * m}},
		"stored well before the change":     {dated: backupsStored(9 * m), lost: []time.Duration{10 * m, 20*m + s}, big: []time.Duration{10 * m}},
		"stored in the seconds before it":   {dated: backupsStored(10*m - storeClockSlack), lost: []time.Duration{20*m + s}},
		"stored after the change":           {dated: backupsStored(12 * m), lost: []time.Duration{20*m + s}},
		"stored after all, or copied later": {dated: backupsStored(2 * time.Hour), unsure: true},
		"dated before the backup began":     {dated: backupsStored(-m), unsure: true},
		"not dated":                         {dated: undated, unsure: true},
	} {
		for _, way := range replayPaths(tc.dated) {
			t.Run(name+"/"+way.name, func(t *testing.T) {
				way.requireOffers(t, tc.unsure, lost, big, honest, tc.lost, tc.big)
				if _, err := way.ask(t, logSince(way.base, lost), way.base); err != nil {
					t.Errorf("exactly the backup: %v", err)
				}
				// The date only chooses what is offered: a time that loses nothing is never refused for it.
				if _, err := way.ask(t, logSince(way.base, honest), way.base.Add(30*m)); err != nil {
					t.Errorf("an honest restore: %v", err)
				}
			})
		}
	}
}

// requireOffers has the path refuse a time near an unsure backup, and otherwise one after the changes lost or too big.
func (p replayPath) requireOffers(t *testing.T, unsure bool, lost, big, honest []loggedChange, afterLost, afterBig []time.Duration) {
	t.Helper()
	if unsure {
		p.requireUnsure(t, logSince(p.base, honest), p.base.Add(14*time.Minute))
		return
	}
	p.requireRefused(t, logSince(p.base, lost), 15*time.Minute, afterLost...)
	p.requireTooLarge(t, logSince(p.base, big), 30*time.Minute, afterBig...)
}

// requireTooLarge has the path refuse wanted for the size of a change, name exactly those times and accept them.
func (p replayPath) requireTooLarge(t *testing.T, log []byte, wanted time.Duration, named ...time.Duration) {
	t.Helper()
	touched, err := p.ask(t, log, p.base.Add(wanted))
	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "a single change of 25 MB") || touched {
		t.Fatalf("err %v, touched %v", err, touched)
	}
	if !strings.Contains(err.Error(), "You can restore to ") || !strings.HasSuffix(err.Error(), "Restoring exactly a backup is never limited this way.") {
		t.Errorf("no way out in %q", err)
	}
	want := []string{}
	for _, when := range named {
		want = append(want, p.base.Add(when).Format(time.RFC3339))
	}
	if times := namedTime.FindAllString(err.Error(), -1); !slices.Equal(times, want) {
		t.Fatalf("%q names %v, want %v", err, times, want)
	}
	for _, when := range named {
		if _, err := p.ask(t, log, p.base.Add(when)); err != nil {
			t.Errorf("the named time %s: %v", when, err)
		}
	}
}

// A time whose changes were not saved: what is offered instead is the last time they were saved to when that is
// surely after the backup, and otherwise the backup itself. Of the next backup only itself is offered.
func TestMySQLUnsavedTimeOffersOnlyTimesSurelyAfterTheBackup(t *testing.T) {
	const m = time.Minute
	const run = "20261011-060000"
	saved := at(6, 10)
	host := func(dated func(string) time.Time) error {
		prefix := "p/runs/"
		key := prefix + run + "-" + serverA + "/" + hostMySQLManifestFile
		runs := readHostMySQLRuns([]S3Object{{Key: key, LastModified: dated(key)}, {Key: prefix + "20261011-120000-" + serverB + "/" + hostMySQLManifestFile}}, prefix)
		_, err := resolveHostMySQLPoint(runs, map[string]hostMySQLShipMark{serverA: {Server: serverA, Through: saved, NextBinlog: "binlog.000005"}}, toTimeOf(at(6, 30)))
		return err
	}
	cluster := func(gap bool, resolve func([]mysqlBackup, map[string]mysqlShipMark) error) func(func(string) time.Time) error {
		return func(dated func(string) time.Time) error {
			keys := []string{catalogPrefix + run + "/" + k8s.MOCODumpFile, catalogPrefix + "20261011-120000/" + k8s.MOCODumpFile}
			objects := []StoredObject{}
			for _, key := range keys {
				objects = append(objects, StoredObject{Key: key, Written: dated(key)})
			}
			marks := map[string]mysqlShipMark{run: {Run: run, FirstBinlog: "binlog.000001", NextBinlog: "binlog.000002", Through: saved, Gap: gap}}
			return resolve(readMySQLBackupObjects(objects, catalogPrefix), marks)
		}
	}
	asked := func(backups []mysqlBackup, marks map[string]mysqlShipMark) error {
		_, err := resolveMySQLRestorePoint(backups, marks, toTimeOf(at(6, 30)))
		return err
	}
	replayed := func(backups []mysqlBackup, marks map[string]mysqlShipMark) error {
		_, _, err := mysqlRestoreAt(backups, marks, at(6, 30))
		return err
	}
	for way, refuse := range map[string]func(func(string) time.Time) error{
		"single host": host, "cluster": cluster(false, asked), "cluster, before the replay": cluster(false, replayed), "cluster, a log lost": cluster(true, replayed),
	} {
		for name, tc := range map[string]struct {
			dated func(string) time.Time
			upTo  string
		}{
			"stored before":    {backupsStored(m), "06:10"},
			"stored after":     {backupsStored(12 * m), "06:00"},
			"stored just then": {backupsStored(10*m - storeClockSlack), "06:00"},
			"not dated":        {undated, "06:00"},
		} {
			want := "2026-10-11T06:30:00Z cannot be reached: the changes made after 2026-10-11T06:10:00Z were not saved. " +
				"Choose 2026-10-11T" + tc.upTo + ":00Z, or exactly the backup of 2026-10-11T12:00:00Z"
			if err := refuse(tc.dated); err == nil || err.Error() != want {
				t.Errorf("%s, %s: %v, want %q", way, name, err, want)
			}
		}
	}
}

func toTimeOf(when time.Time) domain.RestoreRequest {
	return domain.RestoreRequest{TargetTime: zoned(when)}
}

// The dates come with the listing a restore reads anyway: offering times asks the store for no more.
func TestMySQLOfferedTimesCostNoFurtherListing(t *testing.T) {
	const m = time.Minute
	listed := func(dated func(string) time.Time) int {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.restoreReady(t)
		lab.sourceMemory(t, "1Gi")
		lab.files.dated = dated
		lab.files.put(mysqlSourcePrefix()+bigRunKey, mocoBinlogs(t, logSince(at(6, 0), []loggedChange{{bears: 20 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}})))
		_, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, toTimeOf(at(6, 15)))
		if !errors.Is(err, ErrRestoreTargetInvalid) {
			t.Fatalf("err %v", err)
		}
		return lab.objects.listCalls
	}
	if with, without := listed(backupsStored(0)), listed(undated); with != without {
		t.Errorf("listed %d times with times to offer, %d without", with, without)
	}
}

func mysqlSourcePrefix() string {
	return k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))
}

func TestTheStoresListingCarriesItsDates(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		object := `<Contents><Key>%s</Key><Size>7</Size>%s</Contents>`
		_, _ = io.WriteString(w, `<ListBucketResult>`+fmt.Sprintf(object, "a", "<LastModified>2026-10-11T06:01:02.000Z</LastModified>")+fmt.Sprintf(object, "b", "")+`</ListBucketResult>`)
	}))
	t.Cleanup(store.Close)
	uploader, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: store.URL, UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	objects, _, err := uploader.ListObjects(context.Background(), "b", "", "", 10)
	want := []StoredObject{{Key: "a", Size: 7, Written: time.Date(2026, 10, 11, 6, 1, 2, 0, time.UTC)}, {Key: "b", Size: 7}}
	if err != nil || !slices.EqualFunc(objects, want, func(a, b StoredObject) bool {
		return a.Key == b.Key && a.Size == b.Size && a.Written.Equal(b.Written)
	}) {
		t.Fatalf("%+v, %v", objects, err)
	}
}
