package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
