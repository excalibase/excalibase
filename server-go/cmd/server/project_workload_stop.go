package main

import (
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// wireProjectWorkloadStop makes a project deletion take the project's apps,
// routes, custom domains and function runtime down at once (EXC-567). Apps
// and per-project runtimes exist on Kubernetes only.
func wireProjectWorkloadStop(cfg config.AppConfig, k8sClient k8s.KubeClient, provSvc *service.ProvisioningService,
	appDeploySvc *service.AppDeployService) bool {
	if k8sClient == nil || cfg.ProvisionerMode == "docker" {
		return false
	}
	appDeploySvc.SetAppRoutes(cfg.AppHostingEnabled)
	appDeploySvc.SetNamespaceProber(k8sClient)
	provSvc.SetProjectWorkloadStopper(appDeploySvc)
	return true
}

// wireSingleHostTeardown is the single host's form of it: a deletion stops the
// apps first and, before the database goes, removes their containers, disks
// and network, which no namespace deletion takes there (EXC-575).
func wireSingleHostTeardown(runtime *dockerapps.Runtime, provSvc *service.ProvisioningService,
	appDeploySvc *service.AppDeployService) bool {
	if runtime == nil {
		return false
	}
	appDeploySvc.SetAppRoutes(true)
	provSvc.SetProjectWorkloadStopper(appDeploySvc)
	provSvc.SetProjectWorkloadTeardown(runtime)
	return true
}

// wireAppTeardown is what removing a project does with its apps: the single host's teardown, and the held backup of each
// app disk (EXC-944) that comes before it, while the volumes still stand.
func wireAppTeardown(a handlerDepsArgs, appDeploySvc *service.AppDeployService) {
	wireSingleHostTeardown(a.singleHostApps, a.provSvc, appDeploySvc)
	wireHeldAppDisks(a.sqlStore, a.provSvc, apphost.NewPostgresAppStore(a.sqlStore.DB()), heldAppDiskSources{kube: a.k8sClient, runtime: a.singleHostApps,
		opts: k8s.DiskJobOptions{Image: a.cfg.AppDiskToolsImage, RuntimeClass: a.cfg.AppRuntimeClass, Timeout: appDiskReadTimeout}}, a.cfg.Features())
}
