package scheduler

import "github.com/excalibase/provisioning-poc/internal/workqueue"

// Semaphore bounds how many invocations are in flight.
type Semaphore = workqueue.Semaphore

// NewSemaphore returns a semaphore of n slots; see workqueue.NewSemaphore.
func NewSemaphore(n int) *Semaphore { return workqueue.NewSemaphore(n) }
