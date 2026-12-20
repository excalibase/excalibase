package sshhostkey

import (
	"crypto/rand"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

func TestReadReturnsTheStoredKeyAndNeverCreatesOne(t *testing.T) {
	a, b := twoInstances(t)
	if _, err := Read(a); !errors.Is(err, vault.ErrNotFound) {
		t.Fatalf("an empty vault: %v", err)
	}
	if _, err := a.Get("ssh-bastion/host-key"); !errors.Is(err, vault.ErrNotFound) {
		t.Fatalf("reading stored a key: %v", err)
	}
	stored, err := Ensure(a, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	read, err := Read(b)
	if err != nil || read.Fingerprint() != stored.Fingerprint() || read.Fingerprint() == "" {
		t.Fatalf("read %q, stored %q, err %v", read.Fingerprint(), stored.Fingerprint(), err)
	}
}

func TestReadRefusesAnUnusableRecord(t *testing.T) {
	a, _ := twoInstances(t)
	if _, err := a.PutIfAbsent("ssh-bastion/host-key", map[string]string{FieldPrivateKey: "junk"}); err != nil {
		t.Fatal(err)
	}
	if key, err := Read(a); err == nil || key.Fingerprint() != "" {
		t.Fatalf("got %q, %v", key.Fingerprint(), err)
	}
}
