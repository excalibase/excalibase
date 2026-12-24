package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	chimw "github.com/go-chi/chi/v5/middleware"
)

// Parallel walks sign in at the same moment, and the process's password gate is sized to the machine: a
// walk would be told the server is busy where it must be told it is refused.
func init() {
	auth.ConfigurePasswordGate(64, time.Minute)
}

// The route walks send hundreds of thousands of requests and read none of the access log: writing it took
// a tenth of the run, and the go command holds all of it in memory until the package ends.
func init() {
	chimw.DefaultLogger = func(next http.Handler) http.Handler { return next }
}

// keptPolicyFunction seeds the matrix's function and returns what puts it back before a request. It saves
// again only when a request changed or removed it: a save before every request read the store's directory
// and was a quarter of the walks' time.
func keptPolicyFunction(t *testing.T, store *edgefn.FunctionStore) func() {
	t.Helper()
	var seeded []byte
	current := func() []byte {
		function, err := store.Get(matrixProjectA, "x")
		if err != nil || function == nil {
			return nil
		}
		encoded, err := json.Marshal(function)
		if err != nil {
			t.Fatalf("read the seeded function: %v", err)
		}
		return encoded
	}
	restore := func() {
		if seeded != nil && bytes.Equal(current(), seeded) {
			return
		}
		seedPolicyFunction(t, store)
		seeded = current()
	}
	restore()
	return restore
}

// The route walks run in parallel, each on its own harness. What a harness sets for the whole process is held
// by every test that needs it and put back by the last one, since t.Setenv refuses a parallel test.
var heldProcess struct {
	sync.Mutex
	env     map[string]*heldValue
	stderr  *os.File
	devNull *os.File
	silent  int
}

type heldValue struct {
	holders int
	before  string
	wasSet  bool
}

func holdEnv(t *testing.T, key, value string) {
	t.Helper()
	heldProcess.Lock()
	defer heldProcess.Unlock()
	if heldProcess.env == nil {
		heldProcess.env = map[string]*heldValue{}
	}
	held := heldProcess.env[key]
	if held == nil {
		held = &heldValue{}
		held.before, held.wasSet = os.LookupEnv(key)
		heldProcess.env[key] = held
		if err := os.Setenv(key, value); err != nil {
			t.Fatal(err)
		}
	}
	held.holders++
	t.Cleanup(func() {
		heldProcess.Lock()
		defer heldProcess.Unlock()
		if held.holders--; held.holders > 0 {
			return
		}
		delete(heldProcess.env, key)
		if held.wasSet {
			_ = os.Setenv(key, held.before)
			return
		}
		_ = os.Unsetenv(key)
	})
}

// silenceRecovererStacks sends the router's panic stacks nowhere while any test that asked still runs.
func silenceRecovererStacks(t *testing.T) {
	t.Helper()
	heldProcess.Lock()
	defer heldProcess.Unlock()
	if heldProcess.silent == 0 {
		devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		heldProcess.stderr, heldProcess.devNull, os.Stderr = os.Stderr, devNull, devNull
	}
	heldProcess.silent++
	t.Cleanup(func() {
		heldProcess.Lock()
		defer heldProcess.Unlock()
		if heldProcess.silent--; heldProcess.silent == 0 {
			os.Stderr = heldProcess.stderr
			_ = heldProcess.devNull.Close()
		}
	})
}
