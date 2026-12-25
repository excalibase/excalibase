package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// deprovisionBody is the optional JSON body of DELETE /{projectId}.
type deprovisionBody struct {
	// ConfirmDeleteBackups also deletes every backup object under the
	// project's prefix once the project is gone. Absent leaves the choice
	// unstated, which on a retry inherits what the running deletion
	// recorded; false keeps them.
	ConfirmDeleteBackups *bool `json:"confirmDeleteBackups"`
	// LastDatabase is what the page told the user: true that this is the project's last database, false that
	// others stay. A delete that finds otherwise is refused. Absent: no expectation (EXC-946).
	LastDatabase *bool `json:"lastDatabase"`
	// DeleteNow skips the 7-day wait (EXC-1111b). It needs Confirm, the project's id as the person typed it.
	DeleteNow *bool  `json:"deleteNow"`
	Confirm   string `json:"confirm"`
	// WithoutLastBackup deletes with no last backup, the person's choice once one could not be made (EXC-1260).
	WithoutLastBackup bool `json:"withoutLastBackup"`
}

// decodeDeprovisionOptions reads the optional deprovision body. An absent
// field leaves the backup choice unstated — the safe default for a bare
// retry, which must not drop a purge an earlier attempt was told to perform.
// Malformed JSON is an error so a typo can never silently turn into "keep"
// or "delete".
func decodeDeprovisionOptions(r *http.Request) (service.DeprovisionOptions, error) {
	body, err := decodeDeprovisionBody(r)
	if err != nil {
		return service.DeprovisionOptions{}, err
	}
	return body.options(), nil
}

func decodeDeprovisionBody(r *http.Request) (deprovisionBody, error) {
	var body deprovisionBody
	if r.Body == nil {
		return body, nil
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return deprovisionBody{}, err
	}
	return body, nil
}

func (b deprovisionBody) options() service.DeprovisionOptions {
	return service.DeprovisionOptions{DeleteBackups: b.ConfirmDeleteBackups, ExpectLastDatabase: b.LastDatabase,
		WithoutLastBackup: b.WithoutLastBackup}
}
