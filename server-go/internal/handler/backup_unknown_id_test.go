package handler

import (
	"net/http"
	"testing"
)

// EXC-1284: the request is refused at once, in place and into a new project.
func TestARestoreFromAnUnknownBackupIsRefusedAtOnce(t *testing.T) {
	for name, body := range map[string]string{
		"in place":    `{"mode":"in_place","backupId":"no-such-backup","confirmReplace":true}`,
		"new project": `{"backupId":"no-such-backup","newProjectName":"copy"}`,
	} {
		project := backedUpProject()
		h := newRestoreModesHarness(t, project)
		rec, out := h.post(body)
		if rec.Code != http.StatusBadRequest || out["error"] != "backup no-such-backup is not one of this project's completed backups" {
			t.Errorf("%s: %d %v", name, rec.Code, out)
		}
	}
}
