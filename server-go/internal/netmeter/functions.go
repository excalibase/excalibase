package netmeter

import (
	"context"
	"log"
)

// FunctionsAppID is the app id a project's function runtime is metered under, so its egress counts toward
// the owner's monthly allowance like an app's does (EXC-899). No real app has this id.
const FunctionsAppID = "functions"

// FunctionPod is a per-project function runtime pod and the namespace it runs in.
type FunctionPod struct{ UID, Namespace, NodeName string }

// FunctionPodLister lists the live function runtime pods.
type FunctionPodLister interface {
	FunctionPods(ctx context.Context) ([]FunctionPod, error)
}

// NamespaceProjects answers each project namespace's project id.
type NamespaceProjects func(ctx context.Context) (map[string]string, error)

type clusterWithFunctions struct {
	ClusterReader
	functions FunctionPodLister
	projects  NamespaceProjects
}

// WithFunctionRuntimes adds each project's function runtime to the pods a cluster reader names, as the
// project's FunctionsAppID app. A runtime that cannot be listed or attributed is logged and left out: the
// app pods are always still metered.
func WithFunctionRuntimes(base ClusterReader, functions FunctionPodLister, projects NamespaceProjects) ClusterReader {
	return clusterWithFunctions{ClusterReader: base, functions: functions, projects: projects}
}

func (c clusterWithFunctions) AppPods(ctx context.Context) ([]AppPod, error) {
	pods, err := c.ClusterReader.AppPods(ctx)
	if err != nil {
		return nil, err
	}
	functionPods, err := c.functions.FunctionPods(ctx)
	if err != nil {
		log.Printf("net meter: function runtimes are not metered this round: %v", err)
		return pods, nil
	}
	if len(functionPods) == 0 {
		return pods, nil
	}
	byNamespace, err := c.projects(ctx)
	if err != nil {
		log.Printf("net meter: function runtimes are not metered this round: project directory: %v", err)
		return pods, nil
	}
	for _, pod := range functionPods {
		project := byNamespace[pod.Namespace]
		if project == "" {
			log.Printf("net meter: function runtime %s in namespace %q names no project and is not metered", pod.UID, pod.Namespace)
			continue
		}
		pods = append(pods, AppPod{UID: pod.UID, ProjectID: project, AppID: FunctionsAppID, NodeName: pod.NodeName})
	}
	return pods, nil
}
