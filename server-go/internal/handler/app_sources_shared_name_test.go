package handler

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-1185: a database whose name another shares is referenced by its id.
func TestAnAppMayNameADatabaseOfItsProjectByID(t *testing.T) {
	sources := containerSources(t, true)
	for id, want := range map[string]bool{"proj_second": true, "proj_building": false, "proj_b": false} {
		got, err := sources.HasSource("proj_live", apphost.SourceDatabase, id)
		if err != nil || got != want {
			t.Errorf("HasSource(%s) = %v, %v; want %v", id, got, err, want)
		}
	}
}
