package service

import (
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Why a run failed, where the cause is not the customer's statement, is said in our words; the cause is for the log
// (EXC-1070).

// lockStepFailure is a lock that could not be taken: nothing of the script ran.
func lockStepFailure(projectID string, cause error) error {
	log.Printf("ERROR: migration of %s could not take its database lock: %v", projectID, cause)
	return errors.New(dbconn.NotRun)
}

// runFailure is execErr, or our sentence when the run's connection failed.
func runFailure(id, projectID string, execErr error) error {
	text, broken := dbconn.Connection(execErr)
	if !broken {
		// A failure dbconn has no kind for, a refused certificate or login, is known by its words.
		if text = domain.MigrationFailureText(execErr.Error()); text == execErr.Error() {
			return execErr
		}
	}
	log.Printf("ERROR: migration %s of %s lost its database: %v", id, projectID, execErr)
	return errors.New(text)
}
