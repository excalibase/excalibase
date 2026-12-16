package config

import (
	"testing"
)

func TestLoad_NetMeterKubeletSettingsHaveInClusterDefaults(t *testing.T) {
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, name := range []string{"NETMETER_KUBELET_CA_FILE", "NETMETER_KUBELET_TOKEN_FILE", "NETMETER_KUBELET_PORT"} {
		t.Setenv(name, "")
	}
	got := Load().NetMeter
	if got.KubeletCAFile != "/etc/excalibase/kubelet-ca/ca.crt" || got.KubeletTokenFile != "/var/run/secrets/kubernetes.io/serviceaccount/token" || got.KubeletPort != "10250" {
		t.Errorf("defaults = %+v", got)
	}
	t.Setenv("NETMETER_KUBELET_CA_FILE", " /x/ca.crt ")
	t.Setenv("NETMETER_KUBELET_PORT", "10251")
	got = Load().NetMeter
	if got.KubeletCAFile != "/x/ca.crt" || got.KubeletPort != "10251" {
		t.Errorf("overrides = %+v", got)
	}
}
