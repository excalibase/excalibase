package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	dto "github.com/prometheus/client_model/go"
)

// The operations counted when they end FAILED, and whose cause the failure is (EXC-1204).
const (
	OperationCreate      = "create"
	OperationRestore     = "restore"
	OperationCopy        = "copy"
	OperationAddDatabase = "add_database"
	OperationPlanChange  = "plan_change"

	CausePlatform = "platform"
	CauseCustomer = "customer"
)

// failedOperations never carries a project id: the log line beside each count names it.
var failedOperations = newFailedOperations()

func newFailedOperations() *prometheus.CounterVec {
	counter := promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "excalibase_failed_operations_total",
		Help: "Operations that ended failed, by operation and by whose cause it was; an unknown cause counts as platform.",
	}, []string{"operation", "cause"})
	// Every series starts at 0: an increase() over a series that first appears at 1 misses that failure.
	for _, operation := range []string{OperationCreate, OperationRestore, OperationCopy, OperationAddDatabase, OperationPlanChange} {
		for _, cause := range []string{CausePlatform, CauseCustomer} {
			counter.WithLabelValues(operation, cause)
		}
	}
	return counter
}

// OperationFailed records one operation that ended failed.
func OperationFailed(operation, cause string) {
	failedOperations.WithLabelValues(operation, cause).Inc()
}

// FailedOperations reads one count, the value /metrics exposes.
func FailedOperations(operation, cause string) float64 {
	var sample dto.Metric
	if err := failedOperations.WithLabelValues(operation, cause).Write(&sample); err != nil {
		return 0
	}
	return sample.GetCounter().GetValue()
}
