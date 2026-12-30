package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/iotest"
)

// A body that ran out of its time to arrive is one to send again, not a bad one.
func TestAFunctionBodyOutOfTimeIsToBeSentAgain(t *testing.T) {
	h := NewFunctionHandler(nil, nil, nil, nil, nil, "")
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"out of time": {os.ErrDeadlineExceeded, http.StatusServiceUnavailable},
		"broken":      {io.ErrUnexpectedEOF, http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		h.forwardToRuntime(w, httptest.NewRequest(http.MethodPost, "/", iotest.ErrReader(tc.err)), nil, authUnverified)
		if w.Code != tc.want || (tc.want == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") != "") {
			t.Errorf("%s: %d %v", name, w.Code, w.Header())
		}
	}
}
