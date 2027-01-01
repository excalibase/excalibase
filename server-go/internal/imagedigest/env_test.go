package imagedigest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The names of the variables an image sets are read with its volumes, never their values.
func TestVolumesReadsTheNamesOfTheImagesVariables(t *testing.T) {
	registry := newBlobRegistry()
	config, _ := json.Marshal(map[string]any{"config": map[string]any{"Env": []string{"PATH=/bin:/usr/bin", "NODE_EXTRA_CA_CERTS=/certs/a=b.pem", "EMPTY="}}})
	configDigest, configSize := registry.add("application/vnd.oci.image.config.v1+json", config)
	manifest, _ := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": configDigest, "size": configSize}, "layers": []any{}})
	registry.tags["acme/web:v1"], _ = registry.add("application/vnd.oci.image.manifest.v1+json", manifest)
	server := httptest.NewServer(registry)
	t.Cleanup(server.Close)
	declared, _, err := newResolver(server.Client(), true).Volumes(context.Background(), strings.TrimPrefix(server.URL, "http://")+"/acme/web:v1", nil)
	if err != nil || !slices.Equal(declared.Env, []string{"EMPTY", "NODE_EXTRA_CA_CERTS", "PATH"}) {
		t.Fatalf("variables %v (%v)", declared.Env, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", declared), "/certs") {
		t.Error("the answer carries a variable's value")
	}
}
