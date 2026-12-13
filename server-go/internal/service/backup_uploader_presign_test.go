package service

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAPresignedGetNamesOneObjectExpiresAndSavesAsAFile(t *testing.T) {
	uploader, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s", Endpoint: "https://store.example", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	link, err := uploader.PresignGet(context.Background(), "platform-backups", "database/prj-1/db/hb-1.dump", "shop-hb-1.dump", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	if parsed.Host != "store.example" || parsed.Path != "/platform-backups/database/prj-1/db/hb-1.dump" || query.Get("X-Amz-Expires") != "900" {
		t.Fatalf("link %s", link)
	}
	if disposition := query.Get("response-content-disposition"); !strings.HasPrefix(disposition, "attachment") || !strings.Contains(disposition, "shop-hb-1.dump") {
		t.Fatalf("disposition %q", disposition)
	}
}
