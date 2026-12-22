package service

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const (
	heldTestOrigin = "https://api.example.test"
	heldTestObject = "platform-backups/database/" + restoreContainer + "/olddb/hb-1.dump"
)

func (f *restoreFixture) mint(t *testing.T) (*HeldDownloadLink, url.Values) {
	t.Helper()
	link, err := f.restorer.DownloadLink(context.Background(), HeldDownloadRequest{OrgID: restoreOrg, BackupID: restoreBackupID, ActorID: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	return link, parsed.Query()
}

func serveRequest(q url.Values) HeldServeRequest {
	return HeldServeRequest{OrgID: restoreOrg, BackupID: restoreBackupID, Exp: q.Get("exp"), Sig: q.Get("sig"), ClientIP: "192.0.2.1"}
}

// The link a customer gets is on the platform's own address and names nothing about the store (EXC-1136).
func TestADownloadLinkIsOnOurHostShortLivedNamedAndAudited(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	before := time.Now()
	link, q := f.mint(t)
	if !strings.HasPrefix(link.URL, heldTestOrigin+"/storage/v1/object/held-backup/"+restoreOrg+"/"+restoreBackupID+"?") {
		t.Fatalf("link %s", link.URL)
	}
	for _, leak := range []string{"platform-backups", "database/", "olddb", restoreContainer, "store.example", ".dump"} {
		if strings.Contains(link.URL, leak) {
			t.Errorf("the link shows %q: %s", leak, link.URL)
		}
	}
	if len(f.store.reads) != 0 || len(f.store.openedKeys) != 0 {
		t.Fatalf("minting a link reads nothing from the store: %v %v", f.store.reads, f.store.openedKeys)
	}
	if link.Filename != "shop-hb-1.dump" || HeldDownloadLinkTTL != 15*time.Minute || q.Get("sig") == "" {
		t.Fatalf("link %+v ttl %v", link, HeldDownloadLinkTTL)
	}
	if left := link.ExpiresAt.Sub(before); left < HeldDownloadLinkTTL-2*time.Second || left > HeldDownloadLinkTTL+2*time.Second {
		t.Fatalf("expires in %v", left)
	}
	if got := f.audit.actions(); len(got) != 1 || got[0] != "held_backup.download" || f.audit.rows[0].UserID != "u1" {
		t.Fatalf("audit %v", got)
	}
}

func TestAVerifiedLinkOpensTheRecordsOwnObjectWithTheRangeAsked(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	_, q := f.mint(t)
	target, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q))
	if err != nil {
		t.Fatal(err)
	}
	if target.Filename != "shop-hb-1.dump" || target.OrgID != restoreOrg || target.Stat.ETag != "etag-1" || target.Stat.ContentLength != int64(len(restoreObject)) {
		t.Fatalf("target %+v %+v", target, target.Stat)
	}
	obj, err := target.Open(context.Background(), "bytes=3-5")
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Body.Close()
	if got := strings.Join(f.store.reads, ";"); got != "head "+heldTestObject+";get "+heldTestObject || f.store.ranges[0] != "bytes=3-5" {
		t.Fatalf("reads %s ranges %v", got, f.store.ranges)
	}
}

func TestEveryRefusalOfAHeldLinkIsTheSameNotFound(t *testing.T) {
	record := heldBackupRecord()
	good := func(t *testing.T) (*restoreFixture, HeldServeRequest) {
		f := newRestoreFixture(t, record)
		_, q := f.mint(t)
		return f, serveRequest(q)
	}
	for name, spoil := range map[string]func(*restoreFixture, *HeldServeRequest){
		"bad signature": func(_ *restoreFixture, r *HeldServeRequest) { r.Sig = "x" + r.Sig[1:] + "x" },
		"other org":     func(_ *restoreFixture, r *HeldServeRequest) { r.OrgID = "org-2" },
		"other backup":  func(_ *restoreFixture, r *HeldServeRequest) { r.BackupID = "hb-2" },
		"expired":       func(_ *restoreFixture, r *HeldServeRequest) { r.Exp = "1" },
		"purged since":  func(f *restoreFixture, _ *HeldServeRequest) { delete(f.backups.byID, restoreBackupID) },
		"failed since": func(f *restoreFixture, _ *HeldServeRequest) {
			changed := record
			changed.Status = "FAILED"
			f.backups.byID[restoreBackupID] = changed
		},
		"another backup's prefix": func(f *restoreFixture, _ *HeldServeRequest) {
			changed := record
			changed.Location = "s3://platform-backups/database/prj-bbbbbbbbbbbb/olddb/hb-1.dump"
			f.backups.byID[restoreBackupID] = changed
		},
		"object gone": func(f *restoreFixture, _ *HeldServeRequest) { f.store.headErr = storagesvc.ErrObjectNotFound },
	} {
		t.Run(name, func(t *testing.T) {
			f, req := good(t)
			spoil(f, &req)
			if _, err := f.restorer.AuthorizeDownload(context.Background(), req); !errors.Is(err, ErrHeldLinkNotFound) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

type brokenBackups struct{ restoreBackups }

func (brokenBackups) GetRetainedServiceBackup(context.Context, string, string) (*storage.RetainedServiceBackup, error) {
	return nil, errors.New("database is down")
}

// A read that fails is not a "no": the caller is told to try again, not that the backup is gone.
func TestAFailedReadOfAHeldBackupIsNotNotFound(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	_, q := f.mint(t)
	f.store.headErr = errors.New("store timeout")
	if _, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q)); err == nil || errors.Is(err, ErrHeldLinkNotFound) {
		t.Fatalf("store: %v", err)
	}
	f.restorer.backups = brokenBackups{f.backups}
	if _, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q)); err == nil || errors.Is(err, ErrHeldLinkNotFound) {
		t.Fatalf("record: %v", err)
	}
	f.restorer.storage = StaticBackupStorage(nil)
	if _, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q)); !errors.Is(err, ErrBackupStorageNotConfigured) {
		t.Fatalf("no backup storage: %v", err)
	}
}

// Rotating the backup store's secret voids the links already out.
func TestALinkSignedUnderAnotherStoreSecretIsRefused(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	_, q := f.mint(t)
	f.restorer.storage = StaticBackupStorage(&domain.S3Credentials{Bucket: "platform-backups", SecretAccessKey: "rotated"})
	if _, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q)); !errors.Is(err, ErrHeldLinkNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestTheStartOfADownloadIsAuditedWithNoActor(t *testing.T) {
	f := newRestoreFixture(t, heldBackupRecord())
	_, q := f.mint(t)
	target, err := f.restorer.AuthorizeDownload(context.Background(), serveRequest(q))
	if err != nil {
		t.Fatal(err)
	}
	f.restorer.RecordDownloadStart(context.Background(), target, "192.0.2.1", "bytes=3-5")
	row := f.audit.rows[len(f.audit.rows)-1]
	if row.Action != "held_backup.download.start" || row.UserID != "" || row.ResourceID != restoreBackupID || row.IPAddress != "192.0.2.1" {
		t.Fatalf("row %+v", row)
	}
	if !strings.Contains(row.Details, restoreOrg) || !strings.Contains(row.Details, "bytes=3-5") {
		t.Fatalf("details %s", row.Details)
	}
}

// The store a held backup is read through has no way to mint a link: none can name the store again.
func TestTheHeldObjectStoreCannotMintALink(t *testing.T) {
	forbidden := []string{"Presign", "Signed", "Public"}
	for name, typ := range map[string]reflect.Type{
		"HeldObjectStore": reflect.TypeOf((*HeldObjectStore)(nil)).Elem(),
		"*AWSS3Uploader":  reflect.TypeOf(&AWSS3Uploader{}),
	} {
		for i := 0; i < typ.NumMethod(); i++ {
			for _, word := range forbidden {
				if method := typ.Method(i).Name; strings.HasPrefix(method, word) {
					t.Errorf("%s has %s: a held backup is served on our own host", name, method)
				}
			}
		}
	}
}
