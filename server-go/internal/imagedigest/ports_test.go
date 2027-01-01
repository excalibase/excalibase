package imagedigest

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The ports an image EXPOSEs are read with its volumes: TCP ones only, sorted.
func TestVolumesReadsThePortsTheImageNames(t *testing.T) {
	registry := newBlobRegistry()
	config, _ := json.Marshal(map[string]any{"config": map[string]any{"ExposedPorts": map[string]any{
		"8443/tcp": map[string]any{}, "80": map[string]any{}, "53/udp": map[string]any{}, "http": map[string]any{}, "70000/tcp": map[string]any{}, "0/tcp": map[string]any{}}}})
	configDigest, configSize := registry.add("application/vnd.oci.image.config.v1+json", config)
	manifest, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": configDigest, "size": configSize}, "layers": []any{}})
	registry.tags["acme/web:v1"], _ = registry.add("application/vnd.oci.image.manifest.v1+json", manifest)
	server := httptest.NewServer(registry)
	t.Cleanup(server.Close)
	declared, _, err := newResolver(server.Client(), true).Volumes(context.Background(), strings.TrimPrefix(server.URL, "http://")+"/acme/web:v1", nil)
	if err != nil || !slices.Equal(declared.Ports, []int32{80, 8443}) || len(declared.Volumes) != 0 {
		t.Fatalf("declared %+v (%v), want the ports 80 and 8443", declared, err)
	}
}
