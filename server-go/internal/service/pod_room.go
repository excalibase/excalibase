package service

import (
	"slices"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// podRoom counts the pods of resumes under way that the cluster does not show yet.
type podRoom struct {
	mu     sync.Mutex
	orders []*podOrder
}

type podOrder struct {
	namespace    string
	need, before int64
}

func (r *podRoom) enter(namespace string, need int64) *podOrder {
	r.mu.Lock()
	defer r.mu.Unlock()
	order := &podOrder{namespace: namespace, need: need}
	r.orders = append(r.orders, order)
	return order
}

func (r *podRoom) leave(order *podOrder) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.orders = slices.DeleteFunc(r.orders, func(o *podOrder) bool { return o == order })
}

// ahead is what the orders before this one still have to start.
func (r *podRoom) ahead(order *podOrder, capacity k8s.ClusterCapacity) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	order.before = capacity.PodsIn[order.namespace]
	var missing int64
	for _, o := range r.orders {
		if o == order {
			break
		}
		missing += max(0, o.need-max(0, capacity.PodsIn[o.namespace]-o.before))
	}
	return missing
}
