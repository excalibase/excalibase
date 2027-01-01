package storage

import "errors"

// ErrTakenBack says the project got another state since the job last wrote it: the customer, or an older server, took the
// work back. The job does nothing more.
var ErrTakenBack = errors.New("the project was changed beside this job")

// AuditTakenBack is the audit log's name for a job that ended that way.
const AuditTakenBack = "queue.taken_back"
