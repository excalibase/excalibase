package main

import (
	"slices"
	"testing"
)

func TestLoadConfigReadsTheImageLoadSettingTogetherOrNotAtAll(t *testing.T) {
	base := map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}
	cfg, err := loadConfig(env(base))
	if err != nil || cfg.policy.ImageLoadMax != 0 || cfg.policy.BuiltImageRegistries != nil {
		t.Fatalf("unset: %+v %v", cfg.policy, err)
	}
	with := func(extra map[string]string) map[string]string {
		all := map[string]string{"PROXY_NETWORKS": "excalibase-tenants"}
		for key, value := range extra {
			all[key] = value
		}
		return all
	}
	cfg, err = loadConfig(env(with(map[string]string{"PROXY_IMAGE_LOAD_MAX_BYTES": "5368709120",
		"PROXY_BUILT_IMAGE_REGISTRIES": "Registry.Excalibase.Internal, app-registry"})))
	if err != nil || cfg.policy.ImageLoadMax != 5<<30 ||
		!slices.Equal(cfg.policy.BuiltImageRegistries, []string{"registry.excalibase.internal", "app-registry"}) {
		t.Fatalf("set: %+v %v", cfg.policy, err)
	}
	for name, extra := range map[string]map[string]string{
		"a cap alone":            {"PROXY_IMAGE_LOAD_MAX_BYTES": "1024"},
		"registries alone":       {"PROXY_BUILT_IMAGE_REGISTRIES": "registry.excalibase.internal"},
		"a cap that is no size":  {"PROXY_IMAGE_LOAD_MAX_BYTES": "5Gi", "PROXY_BUILT_IMAGE_REGISTRIES": "registry.excalibase.internal"},
		"a cap of zero":          {"PROXY_IMAGE_LOAD_MAX_BYTES": "0", "PROXY_BUILT_IMAGE_REGISTRIES": "registry.excalibase.internal"},
		"a registry with a path": {"PROXY_IMAGE_LOAD_MAX_BYTES": "1024", "PROXY_BUILT_IMAGE_REGISTRIES": "registry.excalibase.internal/x"},
	} {
		if _, err := loadConfig(env(with(extra))); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
