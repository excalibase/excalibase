package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A link's token is a credential for as long as it lives: the access log never prints it, on a held backup's link
// (EXC-1136) or on a file's download and upload links (EXC-1076).
func TestAccessLogDropsALinkToken(t *testing.T) {
	for _, link := range []string{
		"/storage/v1/object/held-backup/o1/hb-1?exp=9&sig=tok3n",
		"/storage/v1/object/sign/p1/files/a.txt?exp=9&sig=tok3n",
		"/storage/v1/object/upload/p1/files/u1?exp=9&size=1&type=text%2Fplain&sig=tok3n",
	} {
		var logged, read string
		handler := custommw.RedactQueryParams(accessLogRedactedParams...)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			logged, read = r.RequestURI, r.URL.Query().Get("sig")
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, link, nil))
		if strings.Contains(logged, "tok3n") || read != "tok3n" {
			t.Errorf("logged %s, handler read %q", logged, read)
		}
	}
}

// The served download has no session: its own token is the credential.
func TestTheHeldBackupDownloadIsAPublicRouteOwnedByItsToken(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		row, found := routepolicy.Lookup(method, "/storage/v1/object/held-backup/o1/hb-1")
		if !found || row.Auth != routepolicy.AuthPublic || row.Owner != routepolicy.OwnerSignedLink {
			t.Errorf("%s: %+v found=%v", method, row, found)
		}
		if !publicRoute(httptest.NewRequest(method, "/storage/v1/object/held-backup/o1/hb-1", nil)) {
			t.Errorf("%s is not public", method)
		}
	}
}

// heldRecordStore is a platform store holding one finished backup.
type heldRecordStore struct{ restoreStore }

func (heldRecordStore) GetRetainedServiceBackup(context.Context, string, string) (*storage.RetainedServiceBackup, error) {
	return &storage.RetainedServiceBackup{ID: "hb-1", OrgID: "o1", ContainerID: "prj-1", ContainerName: "shop", Kind: "database",
		Type: "pg_dump", Status: "COMPLETED", Location: "s3://backups/database/prj-1/db/hb-1.dump"}, nil
}

// The restorer the server builds mints links on the origin file links use.
func TestTheServerBuildsHeldBackupLinksOnThePlatformsOrigin(t *testing.T) {
	provisioning := &service.ProvisioningService{}
	if err := provisioning.SetBackupDefaults(&service.BackupDefaults{AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: "https://store.invalid", Bucket: "backups"}); err != nil {
		t.Fatal(err)
	}
	store := heldRecordStore{restoreStore{newPoolStore(t)}}
	restorer := heldBackupRestorerOf(store, provisioning, k8s.NewMockClient(), nil, heldTestOrigin)
	link, err := restorer.DownloadLink(context.Background(), service.HeldDownloadRequest{OrgID: "o1", BackupID: "hb-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(link.URL, heldTestOrigin+"/storage/v1/object/held-backup/o1/hb-1?") {
		t.Fatalf("link %s", link.URL)
	}
}
