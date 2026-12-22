package handler

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

var storageFigure = regexp.MustCompile(`\d+\s?(Mi|Gi)`)

// Every handler that answers a refusal for lack of the platform's room passes on the refusal's own words, so
// the words carry no figure, node or store (EXC-1066, EXC-1070): one row per site that read Error().
func TestARefusalForLackOfRoomNamesNeitherFiguresNorTheStore(t *testing.T) {
	exceeded := &storagebudget.ExceededError{What: "a new database (1 x 50Gi)", AddBytes: 50 << 30, AllocatedBytes: 10 << 30, BudgetBytes: 20 << 30}
	nodes := &service.NotEnoughNodesError{Instances: 3, Nodes: 2}
	// Each site answers the refusals it knows and reports whether it did.
	sites := map[string]func(w *httptest.ResponseRecorder, err error) bool{
		"create a project": func(w *httptest.ResponseRecorder, err error) bool { return writeProjectCreationError(w, err) },
		"deploy an app":    func(w *httptest.ResponseRecorder, err error) bool { return writeAppDeployRefusal(w, err) },
		"change a cluster": func(w *httptest.ResponseRecorder, err error) bool {
			writeClusterError(w, "p1", "resize", "could not resize", err)
			return true
		},
		"resize a database": func(w *httptest.ResponseRecorder, err error) bool {
			writeClusterChangeError(w, "p1", "resize", err)
			return true
		},
	}
	refusals := map[string]error{
		"storage budget": exceeded,
		"plan size":      service.ErrPlanDoesNotFit,
		"disk room":      service.ErrDiskRoomShort,
		"pod slots":      service.ErrNoPodSlots,
		"too few nodes":  nodes,
		"app capacity":   service.ErrAppCapacity,
	}
	for site, write := range sites {
		answered := 0
		for name, refusal := range refusals {
			w := httptest.NewRecorder()
			if !write(w, refusal) {
				continue
			}
			answered++
			t.Run(site+"/"+name, func(t *testing.T) { assertCustomerReadableRefusal(t, w) })
		}
		if answered == 0 {
			t.Errorf("%s answered none of the refusals: the test proves nothing", site)
		}
	}
}

func assertCustomerReadableRefusal(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error == "" {
		t.Fatalf("no error body: %d %s", w.Code, w.Body.String())
	}
	testutil.AssertNoPlatformWords(t, body.Error)
	if storageFigure.MatchString(w.Body.String()) {
		t.Errorf("a figure reached the customer: %s", w.Body.String())
	}
}
