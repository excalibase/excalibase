package main

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/backfill"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var errMatrixBackfills = errors.New("matrix backfill store is empty")

// matrixBackfillJobs is a job store that holds nothing: past the gates every
// call fails the same way, which is not a gate refusal.
type matrixBackfillJobs struct{}

func (matrixBackfillJobs) Create(context.Context, backfill.Job) (backfill.Job, error) {
	return backfill.Job{}, errMatrixBackfills
}
func (matrixBackfillJobs) Get(context.Context, string, string) (backfill.Job, error) {
	return backfill.Job{}, errMatrixBackfills
}
func (matrixBackfillJobs) List(context.Context, string) ([]backfill.Job, error) {
	return nil, errMatrixBackfills
}
func (matrixBackfillJobs) Save(context.Context, string, int64, backfill.Progress) error { return nil }
func (matrixBackfillJobs) RequestStop(context.Context, string, string) error {
	return errMatrixBackfills
}
func (matrixBackfillJobs) StopRequested(context.Context, string) (bool, error) { return false, nil }
func (matrixBackfillJobs) Reopen(context.Context, string, string) (backfill.Job, error) {
	return backfill.Job{}, errMatrixBackfills
}
func (matrixBackfillJobs) RequestStopProject(context.Context, string) error { return nil }
func (matrixBackfillJobs) ClaimStale(context.Context, time.Duration) ([]backfill.Job, error) {
	return nil, nil
}

func matrixBackfills(instances *fakestore.Instances) *handler.BackfillHandler {
	pools := projectdb.NewOpener(instances, nil, projectdb.OverridesFromEnv(), projectdb.PoolLimits{})
	backfills := handler.NewBackfillHandler(handler.NewSchemaHandler(pools, time.Second), matrixBackfillJobs{}, time.Second)
	backfills.UseManager(backfill.NewManager(context.Background(), matrixBackfillJobs{},
		func(backfill.Job) backfill.Target { return nil }, backfill.Options{}, 1))
	return backfills
}
