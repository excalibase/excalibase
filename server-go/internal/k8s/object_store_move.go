package k8s

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	objectStoreSpec    = "spec"
	objectStoreConfig  = "configuration"
	destinationPathKey = "destinationPath"
	endpointURLKey     = "endpointURL"
)

// RepointObjectStore returns a copy of current that archives to bucket at
// endpoint. The path under the bucket (project, and the archive of a major
// upgrade), credentials, retention and sidecar settings are kept, so only
// where the store lives changes. current is not modified.
func RepointObjectStore(current *unstructured.Unstructured, bucket, endpoint string) (*unstructured.Unstructured, error) {
	if bucket == "" {
		return nil, ErrObjectStoreIncomplete
	}
	destination, _, _ := unstructured.NestedString(current.Object, objectStoreSpec, objectStoreConfig, destinationPathKey)
	rest, found := strings.CutPrefix(destination, "s3://")
	if !found {
		return nil, fmt.Errorf("backup store %s has no s3 destination to move", current.GetName())
	}
	_, path, _ := strings.Cut(rest, "/")
	moved := current.DeepCopy()
	next := "s3://" + bucket
	if path != "" {
		next += "/" + path
	}
	if err := unstructured.SetNestedField(moved.Object, next, objectStoreSpec, objectStoreConfig, destinationPathKey); err != nil {
		return nil, err
	}
	if endpoint == "" {
		unstructured.RemoveNestedField(moved.Object, objectStoreSpec, objectStoreConfig, endpointURLKey)
		return moved, nil
	}
	if err := unstructured.SetNestedField(moved.Object, endpoint, objectStoreSpec, objectStoreConfig, endpointURLKey); err != nil {
		return nil, err
	}
	return moved, nil
}
