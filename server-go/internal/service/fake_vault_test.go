package service

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// --- Fake vault for rollback tests ---

// fakeVault may be used by many deletes at once: its fields are behind mu, and tests reach them through its methods.
type fakeVault struct {
	mu      sync.Mutex
	data    map[string]map[string]string
	deletes []string
	putErr  error
	// failPath makes a Put to exactly this path fail.
	failPath string
	// afterGet runs once after the next Get of exactly this path read it.
	afterGetPath string
	afterGet     func()
}

func newFakeVault() *fakeVault { return &fakeVault{data: map[string]map[string]string{}} }

func (f *fakeVault) Get(p string) (map[string]string, error) {
	d, ok, hook := f.read(p)
	if !ok {
		return nil, fmt.Errorf("%w: %s", vault.ErrNotFound, p)
	}
	if hook != nil {
		hook() // outside the lock: it may use the vault
	}
	return d, nil
}

// read is a copy of a record and the hook that is due after this read.
func (f *fakeVault) read(p string) (map[string]string, bool, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.data[p]
	if !ok || p != f.afterGetPath {
		return maps.Clone(d), ok, nil
	}
	hook := f.afterGet
	f.afterGet = nil
	return maps.Clone(d), true, hook
}
func (f *fakeVault) Put(p string, d map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.put(p, d)
}

// put is Put for a caller that holds mu.
func (f *fakeVault) put(p string, d map[string]string) error {
	if f.putErr != nil {
		return f.putErr
	}
	if f.failPath != "" && p == f.failPath {
		return errors.New("vault put failed")
	}
	f.data[p] = maps.Clone(d)
	return nil
}
func (f *fakeVault) Delete(p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, p)
	delete(f.data, p)
	return nil
}
func (f *fakeVault) DeletePrefix(prefix string) (int, error) {
	if prefix == "" {
		return 0, errors.New("empty prefix")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for k := range f.data {
		if strings.HasPrefix(k, prefix) {
			f.deletes = append(f.deletes, k)
			delete(f.data, k)
			n++
		}
	}
	return n, nil
}
func (f *fakeVault) List(prefix string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for k := range f.data {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, nil
}
func (f *fakeVault) Sealed() bool                  { return false }
func (f *fakeVault) GetPublicKey() (string, error) { return "", nil }
func (f *fakeVault) PutIfAbsent(path string, data map[string]string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.data[path]; ok {
		return false, nil
	}
	return true, f.put(path, data)
}

// What follows is for the tests themselves: they look and write past Get and Put, which the doubles built on this one refuse.

// at is a copy of the record at a path, nil for none.
func (f *fakeVault) at(path string) map[string]string {
	record, _ := f.filed(path)
	return record
}
func (f *fakeVault) filed(path string) (map[string]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	record, ok := f.data[path]
	return maps.Clone(record), ok
}

// all is a copy of everything filed.
func (f *fakeVault) all() map[string]map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]map[string]string, len(f.data))
	for path, record := range f.data {
		out[path] = maps.Clone(record)
	}
	return out
}
func (f *fakeVault) file(path string, record map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[path] = maps.Clone(record)
}

// setField and dropField change one field of a record that is there.
func (f *fakeVault) setField(path, field, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[path][field] = value
}
func (f *fakeVault) dropField(path, field string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data[path], field)
}
func (f *fakeVault) drop(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, path)
}
func (f *fakeVault) empty() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.data)
}

// deleted are the paths deleted so far, in their order.
func (f *fakeVault) deleted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deletes)
}

// failPuts makes every Put fail with err, nil for none.
func (f *fakeVault) failPuts(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putErr = err
}
func (f *fakeVault) failPutsTo(path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPath = path
}
func (f *fakeVault) afterNextGet(path string, hook func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afterGetPath, f.afterGet = path, hook
}
