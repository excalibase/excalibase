package main

import (
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-1268: the check of a restore to a time is wired only when the job store answers this.
var _ service.InPlaceRestoreHistory = (*postgres.RestoreJobsStore)(nil)
