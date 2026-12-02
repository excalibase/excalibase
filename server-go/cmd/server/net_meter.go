package main

import (
	"context"
	"log"
	"sync/atomic"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/enginestats"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// netMeterStarted is whether a meter was built, so the admin console switches
// its egress card only once something is being measured.
var netMeterStarted atomic.Bool

func netMeterRunning() bool { return netMeterStarted.Load() }

// netMeterOn is the netmeter flag; it does not depend on host monitoring.
func netMeterOn(cfg config.AppConfig) bool {
	return features.Enabled(context.Background(), cfg.Features(), features.NetMeter)
}

// netMeterSampler builds the per-app network meter for the metrics loop
// (EXC-844), or nil while the flag is off or what it needs is missing. A
// missing piece is logged and leaves the meter off: it never reads through an
// unverified connection. cluster is the Kubernetes client (nil on a single
// host); store must keep the metering tables.
func netMeterSampler(cfg config.AppConfig, store, cluster any) service.LoopSampler {
	if !netMeterOn(cfg) {
		return nil
	}
	tables, ok := store.(netmeter.Store)
	if !ok {
		log.Printf("net meter: the platform store keeps no metering tables; off")
		return nil
	}
	source := netMeterSource(cfg, cluster, store)
	if source == nil {
		return nil
	}
	log.Printf("net meter: on (%s)", cfg.ProvisionerMode)
	netMeterStarted.Store(true)
	meter := netmeter.NewMeter(source, tables, metricsSampleInterval)
	if owners, ok := store.(netmeter.Owners); ok {
		meter = meter.WithOwners(owners)
	} else {
		log.Printf("net meter: the platform store cannot name project owners; samples carry no owner")
	}
	return meter
}

func netMeterSource(cfg config.AppConfig, cluster, store any) netmeter.Source {
	if cfg.ProvisionerMode == "docker" {
		engine, err := enginestats.New(cfg.DockerHost)
		if err != nil {
			log.Printf("net meter: %v; off", err)
			return nil
		}
		return netmeter.NewDockerSource(engine)
	}
	reader, ok := cluster.(netmeter.ClusterReader)
	if !ok || reader == nil {
		log.Printf("net meter: no Kubernetes client; off")
		return nil
	}
	fetcher, err := netmeter.NewKubeletFetcher(cfg.NetMeter.KubeletCAFile, cfg.NetMeter.KubeletTokenFile, cfg.NetMeter.KubeletPort)
	if err != nil {
		log.Printf("net meter: %v; off", err)
		return nil
	}
	return netmeter.NewKubeSource(withFunctionRuntimes(reader, cluster, store), fetcher)
}

// withFunctionRuntimes adds each project's function runtime to what is metered, so its egress counts toward the
// owner's monthly allowance (EXC-899). Without a way to list the runtimes or to map a namespace to its project
// the apps are metered as before, and that is said at boot.
func withFunctionRuntimes(reader netmeter.ClusterReader, cluster, store any) netmeter.ClusterReader {
	lister, listerOK := cluster.(netmeter.FunctionPodLister)
	projects := namespaceProjectsOf(store)
	if !listerOK || projects == nil {
		log.Printf("net meter: function runtimes are not metered: the cluster client or the project store cannot list them")
		return reader
	}
	return netmeter.WithFunctionRuntimes(reader, lister, projects)
}

// namespaceProjectsOf maps each project namespace to its project from the platform store; nil when the store
// keeps no project list.
func namespaceProjectsOf(store any) netmeter.NamespaceProjects {
	instances, ok := store.(interface {
		FindAll() ([]*domain.DatabaseInstance, error)
	})
	if !ok {
		return nil
	}
	return func(context.Context) (map[string]string, error) {
		all, err := instances.FindAll()
		if err != nil {
			return nil, err
		}
		return uniqueNamespaceProjects(all), nil
	}
}

// uniqueNamespaceProjects leaves out a namespace that two projects claim: its bytes cannot be charged to either.
func uniqueNamespaceProjects(instances []*domain.DatabaseInstance) map[string]string {
	byNamespace := make(map[string]string, len(instances))
	claimedTwice := map[string]bool{}
	for _, instance := range instances {
		if instance.Namespace == "" {
			continue
		}
		if owner, seen := byNamespace[instance.Namespace]; seen && owner != instance.ProjectID {
			claimedTwice[instance.Namespace] = true
		}
		byNamespace[instance.Namespace] = instance.ProjectID
	}
	for namespace := range claimedTwice {
		log.Printf("net meter: namespace %q is claimed by more than one project; its function runtime is not metered", namespace)
		delete(byNamespace, namespace)
	}
	return byNamespace
}
