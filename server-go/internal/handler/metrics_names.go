package handler

import (
	"context"
	"slices"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const primaryCopy = "primary"

// copyNamesForCaller is a sample as the caller reads it: platform staff see the cluster's names, a customer a
// name of each copy's role (EXC-1070). Replicas are numbered in the order of their own names, so a copy keeps
// its name between calls. The sample given is not changed.
func copyNamesForCaller(ctx context.Context, sample domain.DatabaseMetrics) domain.DatabaseMetrics {
	if user := auth.GetUser(ctx); user != nil && auth.SeesRawProvisioningText(user.Role) {
		return sample
	}
	var replicas []string
	for _, pod := range sample.Pods {
		if pod.Role != primaryCopy {
			replicas = append(replicas, pod.Name)
		}
	}
	slices.Sort(replicas)
	pods := slices.Clone(sample.Pods)
	for i, pod := range pods {
		pods[i].Name = primaryCopy
		if pod.Role != primaryCopy {
			pods[i].Name = "replica " + strconv.Itoa(slices.Index(replicas, pod.Name)+1)
		}
	}
	sample.Pods = pods
	return sample
}
