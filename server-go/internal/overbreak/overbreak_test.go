package overbreak_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

type marked struct {
	http.ResponseWriter
	kept, ran int
}

func (m *marked) Keep()       { m.kept++ }
func (m *marked) NothingRan() { m.ran++ }

type wrapper struct{ http.ResponseWriter }

func (w wrapper) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestAMarkReachesTheWriterThroughItsWrappers(t *testing.T) {
	under := &marked{ResponseWriter: httptest.NewRecorder()}
	overbreak.Keep(wrapper{wrapper{under}})
	overbreak.NothingRan(wrapper{under})
	if under.kept != 1 || under.ran != 1 {
		t.Fatalf("kept=%d ran=%d", under.kept, under.ran)
	}
}

// A server without the rewriting writer, and a wrapper that hides it: nothing happens, and no header is left behind.
func TestAMarkWithNobodyToTakeItDoesNothing(t *testing.T) {
	plain := httptest.NewRecorder()
	overbreak.Keep(plain)
	overbreak.NothingRan(wrapper{plain})
	if len(plain.Header()) != 0 {
		t.Fatalf("headers: %v", plain.Header())
	}
}
