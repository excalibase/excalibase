package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// wireReplicaBuilder gives a Kubernetes install the builder that makes a read replica a CNPG replica cluster
// (EXC-956). A single host has none: a create answers 503 there. The routes stay behind FEATURE_READREPLICAS.
func wireReplicaBuilder(cfg config.AppConfig, provSvc *service.ProvisioningService, k8sClient k8s.KubeClient) {
	if k8sClient == nil || cfg.ProvisionerMode == singleHostMode {
		return
	}
	provSvc.UseKubernetesReplicaBuilder()
}
