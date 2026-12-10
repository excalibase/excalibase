package sharedvars

import (
	"errors"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

type memVault struct {
	secrets map[string]map[string]string
	failOn  string
}

func newMemVault() *memVault { return &memVault{secrets: map[string]map[string]string{}} }

func (m *memVault) Get(path string) (map[string]string, error) {
	if m.failOn == "get" {
		return nil, errors.New("vault down")
	}
	record, found := m.secrets[path]
	if !found {
		return nil, vault.ErrNotFound
	}
	return record, nil
}

func (m *memVault) Put(path string, data map[string]string) error {
	if m.failOn == "put" {
		return errors.New("vault down")
	}
	m.secrets[path] = data
	return nil
}

func (m *memVault) Delete(path string) error {
	if m.failOn == "delete" {
		return errors.New("vault down")
	}
	delete(m.secrets, path)
	return nil
}

func (m *memVault) List(prefix string) ([]string, error) {
	if m.failOn == "list" {
		return nil, errors.New("vault down")
	}
	var paths []string
	for path := range m.secrets {
		if strings.HasPrefix(path, prefix) {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

func TestPutThenGetAndNames(t *testing.T) {
	store := New(newMemVault())
	created, err := store.Put("proj-a", "STRIPE_KEY", "sk_1")
	if err != nil || !created {
		t.Fatalf("first put = %v, %v", created, err)
	}
	created, err = store.Put("proj-a", "STRIPE_KEY", "sk_2")
	if err != nil || created {
		t.Fatalf("a second put replaces: %v, %v", created, err)
	}
	if _, err := store.Put("proj-a", "API_URL", "https://x"); err != nil {
		t.Fatal(err)
	}
	if value, err := store.Get("proj-a", "STRIPE_KEY"); err != nil || value != "sk_2" {
		t.Fatalf("get = %q, %v", value, err)
	}
	names, err := store.Names("proj-a")
	if err != nil || strings.Join(names, ",") != "API_URL,STRIPE_KEY" {
		t.Fatalf("names = %v, %v", names, err)
	}
}

func TestProjectsDoNotShareVariables(t *testing.T) {
	store := New(newMemVault())
	if _, err := store.Put("proj-a", "K", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("proj-b", "K"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another project reads it: %v", err)
	}
	if names, _ := store.Names("proj-b"); len(names) != 0 {
		t.Fatalf("names = %v", names)
	}
	// A project id that is a prefix of another's must not list its variables.
	if _, err := store.Put("proj-ab", "K2", "x"); err != nil {
		t.Fatal(err)
	}
	if names, _ := store.Names("proj-a"); strings.Join(names, ",") != "K" {
		t.Fatalf("proj-a names = %v", names)
	}
}

func TestDeleteRemovesAndSaysWhenThereWasNone(t *testing.T) {
	store := New(newMemVault())
	if err := store.Delete("proj-a", "K"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting nothing = %v", err)
	}
	if _, err := store.Put("proj-a", "K", "v"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("proj-a", "K"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("proj-a", "K"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("still there: %v", err)
	}
}

func TestPutRefusesBeyondTheLimitButStillReplaces(t *testing.T) {
	store := New(newMemVault())
	for i := 0; i < MaxVariables; i++ {
		if _, err := store.Put("proj-a", "V"+strconv.Itoa(i), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Put("proj-a", "ONE_TOO_MANY", "x"); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("err = %v, want ErrLimitReached", err)
	}
	if created, err := store.Put("proj-a", "V0", "new"); err != nil || created {
		t.Fatalf("replacing at the limit = %v, %v", created, err)
	}
}

func TestPutRefusesABadNameWithoutTouchingTheVault(t *testing.T) {
	memory := newMemVault()
	store := New(memory)
	for _, name := range []string{"", "a-b", "1A", "A/B", "../x", strings.Repeat("A", 129)} {
		if _, err := store.Put("proj-a", name, "v"); !errors.Is(err, ErrInvalidName) {
			t.Errorf("%q: err = %v", name, err)
		}
	}
	if len(memory.secrets) != 0 {
		t.Fatalf("vault holds %v", memory.secrets)
	}
	if _, err := store.Get("proj-a", "a/b"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("get with a path-shaped name = %v", err)
	}
}

func TestAVaultFailureIsNotMistakenForAbsence(t *testing.T) {
	memory := newMemVault()
	store := New(memory)
	if _, err := store.Put("proj-a", "K", "v"); err != nil {
		t.Fatal(err)
	}
	memory.failOn = "get"
	if _, err := store.Get("proj-a", "K"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("get = %v", err)
	}
	if _, err := store.Put("proj-a", "K", "w"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("put cannot tell create from replace: %v", err)
	}
	memory.failOn = "list"
	if _, err := store.Names("proj-a"); err == nil {
		t.Fatal("names hid a vault failure")
	}
}
