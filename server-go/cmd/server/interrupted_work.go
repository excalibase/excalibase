package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// startInterruptedWork finishes the pauses, resumes and deletions a stopped server left half done (EXC-1479). It
// runs on every server: the project's lease lets one of them work.
func startInterruptedWork(store storage.InstanceStore, deletions service.InterruptedDeletions, pauses *service.PauseService) func() {
	if pauses == nil {
		return service.NewInterruptedWork(store, nil, nil, deletions).Start(context.Background())
	}
	return service.NewInterruptedWork(store, pauses, pauses, deletions).Start(context.Background())
}
