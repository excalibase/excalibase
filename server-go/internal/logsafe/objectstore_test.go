package logsafe

import (
	"fmt"
	"strings"
	"testing"
)

// What a database's log lines say of the platform's object store: its address, its bucket and the key it signs with.
// The key and secret are built at run time from a repeated character, so no key-shaped value is in the source.
var (
	fakeKeyID  = strings.Repeat("Q7", 10)
	fakeSecret = strings.Repeat("zx", 8)
)

var storeLines = fmt.Sprintf(`{"level":"info","msg":"Executing barman-cloud-wal-archive","options":["--endpoint-url","https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com","s3://excalibase-backups/proj-1/wals"]}
{"level":"error","msg":"Could not connect to the endpoint URL: \"https://0123456789abcdef0123456789abcdef.r2.cloudflarestorage.com/excalibase-backups/proj-1/wals/000000010000000000000007\""}
2026-12-21 10:00:00 UTC [41] LOG: archive command: AWS_ACCESS_KEY_ID=%[1]s AWS_ENDPOINT_URL="https://acct.example-store.com"
{"level":"info","bucket":"excalibase-backups","accessKeyId":"%[1]s","secretAccessKey":"%[2]s"}
{"level":"info","msg":"checkpoint complete: wrote 12 buffers (0.1%%)"}`, fakeKeyID, fakeSecret)

var storeWords = []string{"r2.cloudflarestorage", "0123456789abcdef", "excalibase-backups", fakeKeyID, "example-store", fakeSecret}

func TestObjectStoreAddressBucketAndKeysAreRedacted(t *testing.T) {
	got := RedactObjectStore(storeLines)
	for _, word := range storeWords {
		if strings.Contains(got, word) {
			t.Errorf("%q survived the redaction:\n%s", word, got)
		}
	}
}

func TestOrdinaryDatabaseLogLinesAreNotTouched(t *testing.T) {
	line := "2026-12-21 10:00:00 UTC [41] LOG:  checkpoint complete: wrote 12 buffers (0.1%); sync files=3\nERROR:  relation \"orders\" does not exist at character 15"
	if got := RedactObjectStore(line); got != line {
		t.Fatalf("a line that names no object store changed:\n%s", got)
	}
}

func TestEveryRedactedLineStillTellsThatAnArchiveStepRan(t *testing.T) {
	got := RedactObjectStore(storeLines)
	if !strings.Contains(got, "barman-cloud-wal-archive") || !strings.Contains(got, "checkpoint complete") {
		t.Fatalf("the redaction removed more than the store's names:\n%s", got)
	}
}
