package config

import (
	"strings"
	"testing"
)

// S3 access keys are offered where the gateway can be reached: file storage and the address clients are told
// (EXC-1075). Either one missing and the key routes are not there, as for any feature without its settings.
func TestS3Offered_NeedsStorageAndAPublicURL(t *testing.T) {
	storage := FileStorageConfig{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://store.example.test", Bucket: "b"}
	for name, tc := range map[string]struct {
		cfg  AppConfig
		want bool
	}{
		"neither":          {AppConfig{}, false},
		"storage only":     {AppConfig{FileStorage: storage}, false},
		"public url only":  {AppConfig{S3PublicURL: "https://s3.example.test"}, false},
		"storage and addr": {AppConfig{FileStorage: storage, S3PublicURL: "https://s3.example.test"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.cfg.S3Offered(); got != tc.want {
				t.Fatalf("S3Offered() = %v, want %v", got, tc.want)
			}
		})
	}
}

// Server-rendered sites need the install's sites settings and the outbound Worker that filters their egress
// (EXC-1107): exactly what sites.Service reads before it answers a server site.
func TestServerSitesOffered_NeedsSitesAndAnOutboundWorker(t *testing.T) {
	complete := SitesConfig{AccountID: "a", APIToken: "t", DispatchNamespace: "n", BaseDomain: "excalibase.app", HostsKVNamespaceID: "k"}
	withWorker := complete
	withWorker.OutboundWorker = "sites-outbound"
	for name, tc := range map[string]struct {
		cfg  AppConfig
		want bool
	}{
		"sites off":                    {AppConfig{Sites: withWorker}, false},
		"sites on, no worker":          {AppConfig{SitesEnabled: true, Sites: complete}, false},
		"worker named, sites switched": {AppConfig{Sites: withWorker}, false},
		"sites on and a worker":        {AppConfig{SitesEnabled: true, Sites: withWorker}, true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.cfg.ServerSitesOffered(); got != tc.want {
				t.Fatalf("ServerSitesOffered() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnofferedFeatures_NamesTheMissingS3AndServerSitesSettings(t *testing.T) {
	joined := strings.Join(AppConfig{}.UnofferedFeatures(), "\n")
	withStorage := AppConfig{FileStorage: FileStorageConfig{Bucket: "b"}}
	if got := strings.Join(withStorage.UnofferedFeatures(), "\n"); !strings.Contains(got, "S3 access keys is not offered: set S3_PUBLIC_URL") {
		t.Errorf("storage without an address names no S3_PUBLIC_URL:\n%s", got)
	}
	if strings.Contains(joined, "S3 access keys") {
		t.Error("S3 named as missing although there is no file storage to serve")
	}
	if strings.Contains(strings.Join(AppConfig{FileStorage: FileStorageConfig{Bucket: "b"}, S3PublicURL: "https://s3.example.test"}.UnofferedFeatures(), "\n"), "S3 access keys") {
		t.Error("S3 named as missing although offered")
	}
	// Server sites are only worth naming where sites themselves are on.
	on := AppConfig{SitesEnabled: true, Sites: SitesConfig{AccountID: "a", APIToken: "t", DispatchNamespace: "n", BaseDomain: "excalibase.app", HostsKVNamespaceID: "k"}}
	if !strings.Contains(strings.Join(on.UnofferedFeatures(), "\n"), "server-rendered sites is not offered: set SITES_OUTBOUND_WORKER") {
		t.Errorf("sites on without a worker names nothing:\n%s", strings.Join(on.UnofferedFeatures(), "\n"))
	}
	if strings.Contains(joined, "server-rendered sites") {
		t.Error("server sites named although sites are off")
	}
}
