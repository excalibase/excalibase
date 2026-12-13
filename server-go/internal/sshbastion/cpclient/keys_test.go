package cpclient

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	keyA   = "sshk_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	keyB   = "sshk_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	keyC   = "sshk_cccccccccccccccccccccccccccccccc"
	printX = "SHA256:XXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX"
	printY = "SHA256:YYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYYY"
)

// fakeClock is a clock the tests move.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func keyEntry(id, fingerprint string, revoked bool, expires string) string {
	entry := fmt.Sprintf(`{"id":%q,"fingerprint":%q,"revoked":%t`, id, fingerprint, revoked)
	if expires != "" {
		entry += fmt.Sprintf(`,"expiresAt":%q`, expires)
	}
	return entry + "}"
}

func keyPage(cursor string, snapshot bool, entries ...string) string {
	return fmt.Sprintf(`{"cursor":%q,"snapshot":%t,"keys":[%s]}`, cursor, snapshot, strings.Join(entries, ","))
}

type keyRig struct {
	cp    *controlPlane
	cache *KeyCache
	clock *fakeClock
	logs  *bytes.Buffer
}

func newKeyRig(t *testing.T) *keyRig {
	t.Helper()
	cp, srv := newControlPlane(t)
	logs := &bytes.Buffer{}
	clock := &fakeClock{now: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	client := newTestClient(t, srv, nil)
	cache := NewKeyCache(client, KeyCacheConfig{MaxStale: 2 * time.Minute, Now: clock.Now, Logger: slog.New(slog.NewTextHandler(logs, nil))})
	return &keyRig{cp: cp, cache: cache, clock: clock, logs: logs}
}

func (r *keyRig) serve(body string) { r.cp.answer(pathKeys, jsonAnswer(http.StatusOK, body)) }

func (r *keyRig) pull(t *testing.T) {
	t.Helper()
	if err := r.cache.Pull(context.Background()); err != nil {
		t.Fatalf("Pull: %v", err)
	}
}

func assertKey(t *testing.T, cache *KeyCache, fingerprint, wantID string) {
	t.Helper()
	id, ok := cache.KeyIDFor(fingerprint)
	if wantID == "" {
		if ok {
			t.Fatalf("%s resolved to %s, want refused", fingerprint, id)
		}
		return
	}
	if !ok || id != wantID {
		t.Fatalf("%s resolved to %q (%v), want %s", fingerprint, id, ok, wantID)
	}
}

func TestKeyCacheRefusesEveryKeyBeforeTheFirstPull(t *testing.T) {
	rig := newKeyRig(t)
	assertKey(t, rig.cache, printX, "")
}

func TestKeyCacheFirstPullAsksForASnapshotWithTheToken(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
	rig.pull(t)
	req := rig.cp.last(t)
	if req.method != http.MethodGet || req.query != "" || req.auth != "Bearer "+testToken {
		t.Fatalf("sent %s ?%s auth %q", req.method, req.query, req.auth)
	}
	assertKey(t, rig.cache, printX, keyA)
}

func TestKeyCacheSendsTheCursorItWasGiven(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true))
	rig.pull(t)
	rig.serve(keyPage("120", false))
	rig.pull(t)
	if q := rig.cp.last(t).query; q != "after=100" {
		t.Fatalf("second pull sent ?%s", q)
	}
	rig.pull(t)
	if q := rig.cp.last(t).query; q != "after=120" {
		t.Fatalf("third pull sent ?%s", q)
	}
}

func TestKeyCacheAppliesChangesAndTombstones(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, ""), keyEntry(keyB, printY, false, "")))
	rig.pull(t)
	rig.serve(keyPage("110", false, keyEntry(keyA, printX, true, "")))
	rig.pull(t)
	assertKey(t, rig.cache, printX, "")
	assertKey(t, rig.cache, printY, keyB)
}

// A re-added key gets a new id. The old id's tombstone, even served again
// after the new key, removes only the old id: the cache is keyed by id.
func TestKeyCacheReAddedKeyNeverLosesToTheOldRevoke(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
	rig.pull(t)
	rig.serve(keyPage("110", false, keyEntry(keyA, printX, true, ""), keyEntry(keyC, printX, false, "")))
	rig.pull(t)
	assertKey(t, rig.cache, printX, keyC)
	rig.serve(keyPage("110", false, keyEntry(keyC, printX, false, ""), keyEntry(keyA, printX, true, "")))
	rig.pull(t)
	assertKey(t, rig.cache, printX, keyC)
}

// Two active ids for one fingerprint cannot be told apart: refuse until a
// pull settles it.
func TestKeyCacheRefusesAFingerprintTwoActiveKeysShare(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, ""), keyEntry(keyC, printX, false, "")))
	rig.pull(t)
	assertKey(t, rig.cache, printX, "")
}

func TestKeyCacheSnapshotReplacesEverything(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
	rig.pull(t)
	rig.serve(keyPage("300", true, keyEntry(keyB, printY, false, "")))
	rig.pull(t)
	assertKey(t, rig.cache, printX, "")
	assertKey(t, rig.cache, printY, keyB)
}

func TestKeyCacheRefusesAnExpiredKey(t *testing.T) {
	rig := newKeyRig(t)
	expires := rig.clock.Now().Add(30 * time.Second).Format(time.RFC3339Nano)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, expires)))
	rig.pull(t)
	assertKey(t, rig.cache, printX, keyA)
	rig.clock.advance(31 * time.Second)
	rig.pull(t)
	assertKey(t, rig.cache, printX, "")
}

// No pull succeeded within MaxStale: every login is refused, loudly, until
// one does.
func TestKeyCacheGoesStaleAndRefusesEveryLogin(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
	rig.pull(t)
	rig.cp.answer(pathKeys, jsonAnswer(http.StatusServiceUnavailable, `{"error":"try again"}`))
	rig.clock.advance(119 * time.Second)
	if err := rig.cache.Pull(context.Background()); err == nil {
		t.Fatal("a failed pull succeeded")
	}
	assertKey(t, rig.cache, printX, keyA)
	rig.clock.advance(2 * time.Second)
	_ = rig.cache.Pull(context.Background())
	assertKey(t, rig.cache, printX, "")
	if !strings.Contains(rig.logs.String(), "level=ERROR") || !strings.Contains(rig.logs.String(), "stale") {
		t.Fatalf("going stale was not logged loudly: %s", rig.logs.String())
	}
	rig.serve(keyPage("120", false))
	rig.pull(t)
	assertKey(t, rig.cache, printX, keyA)
}

// A bad answer changes nothing: not the keys, not the cursor, not the
// freshness.
func TestKeyCacheBadAnswerChangesNothing(t *testing.T) {
	bad := map[string]string{
		"bad cursor":         keyPage("12a", false),
		"empty cursor":       keyPage("", false),
		"long cursor":        keyPage(strings.Repeat("9", 21), false),
		"no keys":            `{"cursor":"120","snapshot":false}`,
		"null keys":          `{"cursor":"120","snapshot":false,"keys":null}`,
		"bad id":             keyPage("120", false, keyEntry("sshk_nope", printY, false, "")),
		"bad fingerprint":    keyPage("120", false, keyEntry(keyB, "MD5:aa", false, "")),
		"one bad among good": keyPage("120", false, keyEntry(keyA, printX, true, ""), keyEntry("x", printY, false, "")),
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			rig := newKeyRig(t)
			rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
			rig.pull(t)
			rig.clock.advance(time.Minute)
			rig.serve(body)
			if err := rig.cache.Pull(context.Background()); err == nil {
				t.Fatal("a bad answer was taken")
			}
			assertKey(t, rig.cache, printX, keyA)
			rig.clock.advance(61 * time.Second)
			assertKey(t, rig.cache, printX, "")
			rig.serve(keyPage("130", false))
			rig.pull(t)
			if q := rig.cp.last(t).query; q != "after=100" {
				t.Fatalf("the bad answer moved the cursor: ?%s", q)
			}
		})
	}
}

func TestKeyPullFailsClosed(t *testing.T) {
	okBody := keyPage("100", true, keyEntry(keyA, printX, false, ""))
	assertFailsClosed(t, pathKeys, okBody, maxKeysReply, func(c *Client) error {
		_, err := c.Keys(context.Background(), "")
		return err
	})
}

func TestKeyCacheRunPullsUntilCancelled(t *testing.T) {
	rig := newKeyRig(t)
	rig.serve(keyPage("100", true, keyEntry(keyA, printX, false, "")))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		rig.cache.Run(ctx, 5*time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		rig.cp.mu.Lock()
		n := len(rig.cp.requests)
		rig.cp.mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d pulls", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return")
	}
	assertKey(t, rig.cache, printX, keyA)
}
