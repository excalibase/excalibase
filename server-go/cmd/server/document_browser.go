package main

import (
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// buildDocumentBrowser wires the document browser, which reaches a project's
// gateway as its own Mongo login from vault. It needs Kubernetes, or a single
// host's engine, to find the gateway and its CA; without either it mounts nothing.
func buildDocumentBrowser(k8sClient k8s.KubeClient, docker provisioner.DockerClient, vc vaultclient.VaultClient, store storage.InstanceStore) *handler.DocumentBrowserHandler {
	connector := buildDocumentConnector(k8sClient, docker, vc, store)
	if connector == nil {
		return nil
	}
	options := docbrowser.Options{Hold: documentHold(k8sClient, docker, store)}
	return handler.NewDocumentBrowserHandler(docbrowser.NewService(connector, options))
}

// documentHold reads the disk guard's hold, which only Kubernetes databases get.
func documentHold(k8sClient k8s.KubeClient, docker provisioner.DockerClient, store storage.InstanceStore) docbrowser.HoldReader {
	if k8sClient == nil || docker != nil {
		return nil
	}
	return docbrowser.ClusterHold(store, k8sClient)
}

// buildDocumentConnector reaches a project's gateway as the document
// browser's login, or is nil without a vault and a way to find gateways.
func buildDocumentConnector(k8sClient k8s.KubeClient, docker provisioner.DockerClient, vc vaultclient.VaultClient, store storage.InstanceStore) *docbrowser.GatewayConnector {
	if vc == nil || (k8sClient == nil && docker == nil) {
		return nil
	}
	config := docbrowser.GatewayConnectorConfig{Projects: store, Credentials: vc, Cluster: k8sClient}
	if docker != nil {
		config.SingleHost = singleHostGateways{docker: docker}
	}
	return docbrowser.NewGatewayConnector(config)
}
