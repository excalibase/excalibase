package service

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// foundProject is the project's row. ErrProjectNotFound only when there is
// none: a row that could not be read is storage.ErrReadFailed (EXC-1422).
func foundProject(store storage.InstanceStore, projectID string) (*domain.DatabaseInstance, error) {
	inst, err := store.FindByProjectID(projectID)
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf(namedFormat, ErrProjectNotFound, projectID)
	}
	return inst, nil
}

// theProject names the row in the error of a read that failed.
const theProject = "the project"
