package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestWriteActivityError_AnswersByWhatWentWrong(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"not a listed session": {service.ErrCancelInput, http.StatusBadRequest},
		"mysql":                {fmt.Errorf("x: %w", service.ErrActivityPostgresOnly), http.StatusConflict},
		"statistics off":       {service.ErrQueryStatsOff, http.StatusConflict},
		"anything else":        {errors.New("exec failed: secret detail"), http.StatusInternalServerError},
	} {
		w := httptest.NewRecorder()
		writeActivityError(w, "p1", "read", tc.err)
		if w.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.want)
		}
		if tc.want == http.StatusInternalServerError && w.Body.String() != "" && strings.Contains(w.Body.String(), "secret detail") {
			t.Errorf("%s: the cause reached the client: %s", name, w.Body.String())
		}
	}
}

func TestActivityHandler_SaysWhetherTheCallerMayCancel(t *testing.T) {
	for role, want := range map[string]bool{
		domain.OrgRoleViewer:    false,
		domain.OrgRoleDeveloper: true,
		domain.OrgRoleAdmin:     true,
	} {
		f := newQueryStatsFixture(t, role)
		f.mock.ExecOutput["org1-test-db/test-db-postgres-1"] = `{"total":0,"sessions":[]}`
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/provision/test-db/slow-queries/activity", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", role, w.Code, w.Body)
		}
		var body struct {
			Engine     string `json:"engine"`
			CanCancel  bool   `json:"canCancel"`
			CanExplain bool   `json:"canExplain"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Engine != "postgresql" || body.CanCancel != want || body.CanExplain != want {
			t.Errorf("%s: %s (%v)", role, w.Body, err)
		}
	}
}
