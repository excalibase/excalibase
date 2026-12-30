package auth

import (
	"encoding/base64"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

var (
	formerWork  = hashWork{memory: 64 * 1024, passes: 3, threads: 4}
	currentWork = hashWork{memory: 19 * 1024, passes: 2, threads: 1}
)

type hashWork struct {
	memory, passes uint32
	threads        uint8
}

// watchHashing records every argon2 run; during is called inside each one.
func watchHashing(t *testing.T, during func()) *[]hashWork {
	t.Helper()
	done := &[]hashWork{}
	previous := deriveKey
	t.Cleanup(func() { deriveKey = previous })
	deriveKey = func(password, salt []byte, passes, memory uint32, threads uint8, keyLen uint32) []byte {
		*done = append(*done, hashWork{memory: memory, passes: passes, threads: threads})
		during()
		return previous(password, salt, passes, memory, threads, keyLen)
	}
	return done
}

// refusalHashes is every kind of stored hash a refused check can meet.
func refusalHashes(password string) map[string]string {
	zeroKey := base64.RawStdEncoding.EncodeToString(make([]byte, 32))
	return map[string]string{
		"former cost":     hashAtCost(password, 64*1024, 3, 4),
		"current cost":    hashAtCost(password, 19*1024, 2, 1),
		"unknown name":    currentHashPrefix + "c2l4dGVlbi1ieXRlLXNsdA$" + zeroKey,
		"another cost":    hashAtCost(password, 1024, 3, 4),
		"no password":     "",
		"not argon2id":    "$2a$10$IevCHEIm2tE4uQg50oah3eZsCPQ0qsaHOrchTH1uMLn9/cMFwlt52",
		"cut off":         "$argon2id$v=19$m=19456,t=2,p=1",
		"too costly":      "$argon2id$v=19$m=4294967295,t=2,p=1$c2FsdA$" + zeroKey,
		"unreadable salt": currentHashPrefix + "!!$" + zeroKey,
		"unreadable key":  currentHashPrefix + "c2FsdA$!!",
	}
}

// A refusal costs the same whatever is stored, so its answer time does not tell
// whether there is an account.
func TestARefusedPasswordSpendsBothCostsOnce(t *testing.T) {
	password := testutil.FixturePassword("refusal")
	for name, stored := range refusalHashes(password) {
		t.Run(name, func(t *testing.T) {
			done := watchHashing(t, func() {})
			if CheckPassword(password+"x", stored) {
				t.Fatal("a wrong password verified")
			}
			if runsOf(*done, formerWork) != 1 || runsOf(*done, currentWork) != 1 {
				t.Errorf("want each cost once: %+v", *done)
			}
			// Only a hash of another cost adds a run of its own.
			want := 2
			if name == "another cost" {
				want = 3
			}
			if len(*done) != want {
				t.Errorf("runs: %+v", *done)
			}
		})
	}
}

func runsOf(done []hashWork, cost hashWork) (n int) {
	for _, work := range done {
		if work == cost {
			n++
		}
	}
	return n
}

func TestARightPasswordSpendsOnlyItsOwnCost(t *testing.T) {
	password := testutil.FixturePassword("right")
	for _, want := range []hashWork{formerWork, currentWork} {
		stored := hashAtCost(password, want.memory, want.passes, want.threads)
		done := watchHashing(t, func() {})
		if !CheckPassword(password, stored) || !slices.Equal(*done, []hashWork{want}) {
			t.Errorf("runs for a right password: %+v, want %+v", *done, want)
		}
	}
}

// queueBehindFirstRun puts a second caller in line while the first run is
// computed, and sends how many runs were done when that caller got the place.
func queueBehindFirstRun(t *testing.T) (*[]hashWork, chan int) {
	t.Helper()
	var done *[]hashWork
	seen := make(chan int, 1)
	queued := false
	done = watchHashing(t, func() {
		if queued {
			return
		}
		queued = true
		go func() {
			if err := RunInPasswordGate("", func() { seen <- len(*done) }); err != nil {
				seen <- -1
			}
		}()
		time.Sleep(50 * time.Millisecond) // it queues behind this check
	})
	return done, seen
}

// Both runs happen in one turn: a second turn could be refused or delayed on its
// own, which would show which hash is stored.
func TestARefusalSpendsBothCostsInOnePlaceOfTheGate(t *testing.T) {
	password := testutil.FixturePassword("one-place")
	for name, stored := range refusalHashes(password) {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(ConfigurePasswordGate(1, 5*time.Second))
			done, seen := queueBehindFirstRun(t)
			CheckPassword(password+"x", stored)
			if ran := len(*done); ran < 2 {
				t.Fatalf("runs: %+v", *done)
			}
			if got := <-seen; got != len(*done) {
				t.Fatalf("another caller got the place after %d of %d runs", got, len(*done))
			}
		})
	}
}

func TestAFullGateRefusesEveryStoredHashWithoutHashing(t *testing.T) {
	password := testutil.FixturePassword("full")
	t.Cleanup(ConfigurePasswordGate(0, time.Millisecond))
	for name, stored := range refusalHashes(password) {
		done := watchHashing(t, func() {})
		if CheckPassword(password, stored) || len(*done) != 0 {
			t.Errorf("%s: runs %+v, want a refusal without work", name, *done)
		}
	}
}
