package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// credentials is the platform's backup store as a credential. KeyReload, when set, reads the key
// again on every use, so a key rotated in the platform's secret is followed without a restart
// (EXC-1061); a read that fails leaves the key it last returned.
func (d *BackupDefaults) credentials() *domain.S3Credentials {
	id, secret := d.AccessKeyID, d.SecretAccessKey
	if d.KeyReload != nil {
		if reloaded, reloadedSecret, ok := d.KeyReload(); ok {
			id, secret = reloaded, reloadedSecret
		}
	}
	return &domain.S3Credentials{AccessKeyID: id, SecretAccessKey: secret, Bucket: d.Bucket, Region: d.Region, Endpoint: d.Endpoint}
}

// BackupKeyFromDir reads the key from a mounted Secret's files, which Kubernetes keeps current,
// unlike an environment variable. A pair that cannot be read whole (mid-update, mount gone) answers
// with the last good one, so the platform is never left with half a key; none yet answers false.
func BackupKeyFromDir(dir string) func() (string, string, bool) {
	return backupKeyFromReader(func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) })
}

// backupKeyFromReader reads the pair twice and takes it only when both reads agree: the two files are
// updated together but read one after the other, so a single read can pair an old id with a new secret.
func backupKeyFromReader(read func(name string) ([]byte, error)) func() (string, string, bool) {
	var mu sync.Mutex
	var last [2]string
	pair := func() (string, string, bool) {
		id, idErr := read("access-key-id")
		secret, secretErr := read("secret-access-key")
		trimmedID, trimmedSecret := strings.TrimSpace(string(id)), strings.TrimSpace(string(secret))
		return trimmedID, trimmedSecret, idErr == nil && secretErr == nil && trimmedID != "" && trimmedSecret != ""
	}
	return func() (string, string, bool) {
		mu.Lock()
		defer mu.Unlock()
		firstID, firstSecret, firstOK := pair()
		secondID, secondSecret, secondOK := pair()
		if firstOK && secondOK && firstID == secondID && firstSecret == secondSecret {
			last = [2]string{firstID, firstSecret}
		}
		return last[0], last[1], last[0] != ""
	}
}
