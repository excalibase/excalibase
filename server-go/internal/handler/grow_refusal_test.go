package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// A disk that cannot grow says that: nothing is being created, and waiting does not make room (EXC-1193).
func TestADiskThatCannotGrowSaysSo(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter){
		"an app disk": func(w http.ResponseWriter) {
			(&AppDeployHandler{}).writeDiskError(w, fmt.Errorf("grow: %w", k8s.ErrNoVolumeRoom))
		},
		"a database disk": func(w http.ResponseWriter) {
			writeClusterError(w, "p", "resize", errClusterChangeFailed, service.ErrDiskRoomShort)
		},
	} {
		rec := httptest.NewRecorder()
		write(rec)
		want := `{"error":"` + domain.MsgNoRoomToGrow + `","status":409}` + "\n"
		if rec.Code != http.StatusConflict || rec.Body.String() != want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}
