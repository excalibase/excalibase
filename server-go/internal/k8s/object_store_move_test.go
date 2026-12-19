package k8s

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestRepointObjectStoreKeepsThePathCredentialsAndRetention(t *testing.T) {
	original, err := BuildBackupObjectStore("p1", "ns", ObjectStoreOpts{EndpointURL: "http://old", Bucket: "old", SecretName: "backup-s3-creds"}, 30)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := RepointObjectStore(original, "new", "https://new")
	if err != nil {
		t.Fatal(err)
	}
	cfg := func(o *unstructured.Unstructured, key string) string {
		v, _, _ := unstructured.NestedString(o.Object, "spec", "configuration", key)
		return v
	}
	if cfg(moved, "destinationPath") != "s3://new/p1" || cfg(moved, "endpointURL") != "https://new" {
		t.Errorf("moved to %q at %q", cfg(moved, "destinationPath"), cfg(moved, "endpointURL"))
	}
	if cfg(original, "destinationPath") != "s3://old/p1" || cfg(original, "endpointURL") != "http://old" {
		t.Error("the input was modified")
	}
	retention, _, _ := unstructured.NestedString(moved.Object, "spec", "retentionPolicy")
	secret, _, _ := unstructured.NestedString(moved.Object, "spec", "configuration", "s3Credentials", "accessKeyId", "name")
	if retention != "30d" || secret != "backup-s3-creds" {
		t.Errorf("retention %q, secret %q: not carried over", retention, secret)
	}
}

func TestRepointObjectStoreKeepsAMajorUpgradeArchivePath(t *testing.T) {
	original := objectStore("s", "ns", map[string]interface{}{"configuration": map[string]interface{}{
		"destinationPath": ArchiveDestinationPath("old", "p1", "pg17"), "endpointURL": "http://old",
	}})
	moved, err := RepointObjectStore(original, "new", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, _, _ := unstructured.NestedString(moved.Object, "spec", "configuration", "destinationPath"); got != "s3://new/p1/cloud" {
		t.Errorf("destination %q", got)
	}
	if _, has, _ := unstructured.NestedString(moved.Object, "spec", "configuration", "endpointURL"); has {
		t.Error("an empty endpoint must drop the old one (AWS default)")
	}
}

func TestRepointObjectStoreRefusesWhatItCannotParse(t *testing.T) {
	odd := objectStore("s", "ns", map[string]interface{}{"configuration": map[string]interface{}{"destinationPath": "gs://x/p"}})
	if _, err := RepointObjectStore(odd, "new", ""); err == nil {
		t.Error("a non-s3 destination was rewritten")
	}
	if _, err := RepointObjectStore(odd, "", ""); err == nil {
		t.Error("an empty bucket was accepted")
	}
}
