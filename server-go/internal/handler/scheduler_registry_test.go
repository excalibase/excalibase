package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/lib/pq"
)

type registryRead struct {
	edgefn.Store
	err error
}

func (r registryRead) Get(string, string) (*edgefn.Function, error) { return nil, r.err }

// EXC-1368: only a platform that does not answer stops a batch; a record that cannot be decoded is its own.
func TestSchedulerRegistry_TellsABadRecordFromASilentPlatform(t *testing.T) {
	var target struct{ When int }
	decode := json.Unmarshal([]byte(`{"When":123456789012345678901234567890}`), &target)
	for name, c := range map[string]struct {
		err       error
		badRecord bool
	}{
		"a record that does not decode": {fmt.Errorf("unmarshal function: %w", decode), true},
		"a read the database refused":   {&pq.Error{Code: "42501", Message: "permission denied"}, true},
		"a read nobody answered":        {context.DeadlineExceeded, false},
	} {
		_, err := storeRegistry{store: registryRead{err: c.err}}.HasFunction("proj_a", "jobs")
		if err == nil || errors.Is(err, scheduler.ErrRecordUnreadable) != c.badRecord {
			t.Errorf("%s: %v", name, err)
		}
		if c.badRecord && strings.Contains(err.Error(), "123456789012345678901234567890") {
			t.Errorf("the error carries the record's content: %v", err)
		}
		var refused *pq.Error
		if errors.As(c.err, &refused) && !strings.Contains(err.Error(), refused.Message) {
			t.Errorf("%s: the database's words are lost: %v", name, err)
		}
	}
}
