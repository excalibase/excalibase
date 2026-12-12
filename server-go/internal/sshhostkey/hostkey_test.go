package sshhostkey

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"golang.org/x/crypto/ssh"
)

func unsealedVault(t *testing.T, store vault.VaultStore) *vault.Vault {
	t.Helper()
	v, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	res, err := v.Init(1, 1)
	if errors.Is(err, vault.ErrAlreadyInit) {
		return v
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Unseal(res.Shares[0]); err != nil {
		t.Fatal(err)
	}
	return v
}

// twoInstances are two control-plane replicas on one vault store, as two pods
// share one platform database.
func twoInstances(t *testing.T) (a, b *vault.Vault) {
	t.Helper()
	store := vault.NewMemoryStore()
	a, err := vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Init(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err = vault.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []*vault.Vault{a, b} {
		if _, err := v.Unseal(res.Shares[0]); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

// rendezvous makes both callers see an empty path before either writes, so
// both generate a key and both try to store it.
type rendezvous struct {
	Secrets
	gate *sync.WaitGroup
}

func (r rendezvous) Get(path string) (map[string]string, error) {
	data, err := r.Secrets.Get(path)
	if errors.Is(err, vault.ErrNotFound) {
		r.gate.Done()
		r.gate.Wait()
	}
	return data, err
}

// raceEnsure runs Ensure on both instances at once, each past an empty read
// before either writes.
func raceEnsure(t *testing.T, a, b *vault.Vault) (HostKey, HostKey) {
	t.Helper()
	gate := &sync.WaitGroup{}
	gate.Add(2)
	type outcome struct {
		key HostKey
		err error
	}
	results := make(chan outcome, 2)
	for _, v := range []*vault.Vault{a, b} {
		go func() {
			key, err := Ensure(rendezvous{Secrets: v, gate: gate}, rand.Reader)
			results <- outcome{key, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("ensure: %v %v", first.err, second.err)
	}
	return first.key, second.key
}

func storedFingerprint(t *testing.T, v *vault.Vault) string {
	t.Helper()
	stored, err := v.Get(domain.SSHBastionHostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey([]byte(stored[FieldPrivateKey]))
	if err != nil {
		t.Fatal(err)
	}
	return ssh.FingerprintSHA256(signer.PublicKey())
}

func TestEnsureOnTwoInstancesStoresOneKeyAndBothServeIt(t *testing.T) {
	for round := range 20 {
		a, b := twoInstances(t)
		first, second := raceEnsure(t, a, b)
		if first.Fingerprint() != second.Fingerprint() {
			t.Fatalf("round %d: the instances serve different keys %s and %s", round, first.Fingerprint(), second.Fingerprint())
		}
		if first.Created() == second.Created() {
			t.Fatalf("round %d: created %v and %v, want exactly one writer", round, first.Created(), second.Created())
		}
		if storedFingerprint(t, a) != first.Fingerprint() {
			t.Fatalf("round %d: the stored key is not the one served", round)
		}
	}
}

func TestEnsureKeepsAnExistingKey(t *testing.T) {
	v := unsealedVault(t, vault.NewMemoryStore())
	first, err := Ensure(v, rand.Reader)
	if err != nil || !first.Created() {
		t.Fatalf("first = %v %v", first.Created(), err)
	}
	again, err := Ensure(v, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if again.Created() || again.Fingerprint() != first.Fingerprint() {
		t.Fatalf("a second ensure replaced the key: created=%v %s != %s", again.Created(), again.Fingerprint(), first.Fingerprint())
	}
}

func TestEnsureMakesAnEd25519Key(t *testing.T) {
	v := unsealedVault(t, vault.NewMemoryStore())
	key, err := Ensure(v, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if key.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("type = %s", key.PublicKey().Type())
	}
	if !strings.HasPrefix(key.Fingerprint(), "SHA256:") {
		t.Fatalf("fingerprint = %s", key.Fingerprint())
	}
}

// A stored record that is not a usable Ed25519 key is refused and kept: the
// control plane never replaces a host key on its own, since every customer
// would then see a changed key.
func TestEnsureRefusesAndKeepsAStoredKeyItCannotUse(t *testing.T) {
	firstKey, err := Ensure(unsealedVault(t, vault.NewMemoryStore()), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := generate(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	otherPublic := string(ssh.MarshalAuthorizedKey(other.PublicKey()))
	cases := map[string]map[string]string{
		"not a key":           {FieldPrivateKey: "garbage", FieldPublicKey: "garbage"},
		"no private key":      {FieldPublicKey: otherPublic},
		"public half differs": {FieldPrivateKey: privatePEM(t, other), FieldPublicKey: string(ssh.MarshalAuthorizedKey(firstKey.PublicKey()))},
		"not ed25519":         ecdsaRecord(t),
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			v := unsealedVault(t, vault.NewMemoryStore())
			if err := v.Put(domain.SSHBastionHostKeyPath, record); err != nil {
				t.Fatal(err)
			}
			if _, err := Ensure(v, rand.Reader); err == nil {
				t.Fatal("an unusable stored key was accepted")
			}
			kept, err := v.Get(domain.SSHBastionHostKeyPath)
			if err != nil || kept[FieldPrivateKey] != record[FieldPrivateKey] {
				t.Fatal("the stored record was replaced")
			}
		})
	}
}

// failingSecrets fails every call; the error must not leak through as a key.
type failingSecrets struct{ err error }

func (f failingSecrets) Get(string) (map[string]string, error) { return nil, f.err }
func (f failingSecrets) PutIfAbsent(string, map[string]string) (bool, error) {
	return false, f.err
}

func TestEnsureFailsWhenTheVaultIsAway(t *testing.T) {
	if _, err := Ensure(failingSecrets{err: vault.ErrSealed}, rand.Reader); err == nil {
		t.Fatal("a sealed vault produced a key")
	}
}

// losingWrite reports the path taken but then cannot read it: the loser must
// fail rather than serve the key it generated.
type losingWrite struct{ getCalls int }

func (l *losingWrite) Get(string) (map[string]string, error) {
	l.getCalls++
	if l.getCalls == 1 {
		return nil, vault.ErrNotFound
	}
	return nil, errors.New("read failed")
}
func (l *losingWrite) PutIfAbsent(string, map[string]string) (bool, error) { return false, nil }

func TestEnsureNeverServesItsOwnKeyAfterLosingTheRace(t *testing.T) {
	if key, err := Ensure(&losingWrite{}, rand.Reader); err == nil {
		t.Fatalf("the loser served %s", key.Fingerprint())
	}
}

// The private key never leaves through the value Ensure returns, its errors or
// a log line.
func TestHostKeyNeverPrintsPrivateMaterial(t *testing.T) {
	v := unsealedVault(t, vault.NewMemoryStore())
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	key, err := Ensure(v, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	logCreated(logger, key)
	stored, err := v.Get(domain.SSHBastionHostKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(stored[FieldPrivateKey]))
	if block == nil {
		t.Fatal("the stored key is not PEM")
	}
	material := base64.StdEncoding.EncodeToString(block.Bytes)[:48]
	for _, shown := range []string{fmt.Sprintf("%v", key), fmt.Sprintf("%+v", key), fmt.Sprintf("%#v", key), logs.String()} {
		if strings.Contains(shown, "PRIVATE KEY") || strings.Contains(shown, material) {
			t.Fatalf("private material shown: %s", shown)
		}
	}
	if !strings.Contains(logs.String(), key.Fingerprint()) {
		t.Fatalf("the log does not name the fingerprint: %s", logs.String())
	}
}

func TestKnownHostsLine(t *testing.T) {
	v := unsealedVault(t, vault.NewMemoryStore())
	key, err := Ensure(v, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	line := key.KnownHostsLine("ssh.db.example.com", 2222)
	if !strings.HasPrefix(line, "[ssh.db.example.com]:2222 ssh-ed25519 ") {
		t.Fatalf("line = %q", line)
	}
	_, hosts, parsed, _, _, err := ssh.ParseKnownHosts([]byte(line))
	if err != nil || len(hosts) != 1 || ssh.FingerprintSHA256(parsed) != key.Fingerprint() {
		t.Fatalf("parsed %v %v", hosts, err)
	}
	if got := key.KnownHostsLine("ssh.db.example.com", 22); !strings.HasPrefix(got, "ssh.db.example.com ssh-ed25519 ") {
		t.Fatalf("port 22 line = %q", got)
	}
}

// Keep retries until the vault answers and then stops.
func TestKeepRetriesUntilTheKeyIsStored(t *testing.T) {
	v := unsealedVault(t, vault.NewMemoryStore())
	flaky := &flakySecrets{Secrets: v, failures: 3}
	done := make(chan HostKey, 1)
	go func() { done <- Keep(t.Context(), flaky, rand.Reader, time.Millisecond, slog.New(slog.DiscardHandler)) }()
	select {
	case key := <-done:
		if key.Fingerprint() == "" {
			t.Fatal("no key after the vault answered")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Keep did not finish after the vault answered")
	}
	if flaky.calls < 4 {
		t.Fatalf("calls = %d, want retries", flaky.calls)
	}
}

func TestKeepStopsWithItsContext(t *testing.T) {
	ctx, cancel := cancellable(t)
	done := make(chan struct{})
	go func() {
		Keep(ctx, failingSecrets{err: vault.ErrSealed}, rand.Reader, time.Millisecond, slog.New(slog.DiscardHandler))
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Keep ignored its context")
	}
}

type flakySecrets struct {
	Secrets
	mu       sync.Mutex
	failures int
	calls    int
}

func (f *flakySecrets) Get(path string) (map[string]string, error) {
	f.mu.Lock()
	f.calls++
	failing := f.calls <= f.failures
	f.mu.Unlock()
	if failing {
		return nil, vault.ErrSealed
	}
	return f.Secrets.Get(path)
}
