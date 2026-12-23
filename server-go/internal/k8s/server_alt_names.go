package k8s

import (
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	certificatesField      = "certificates"
	serverAltDNSNamesField = "serverAltDNSNames"
)

// WithServerAltDNSNames is the cluster with the names added to what its server certificate answers to, and whether
// that changed it. CloudNativePG signs the certificate again and reloads it; nothing restarts.
func WithServerAltDNSNames(cluster *unstructured.Unstructured, names []string) (*unstructured.Unstructured, bool, error) {
	have, _, err := unstructured.NestedStringSlice(cluster.Object, "spec", certificatesField, serverAltDNSNamesField)
	if err != nil {
		return nil, false, err
	}
	changed := false
	for _, name := range names {
		if !slices.Contains(have, name) {
			have, changed = append(have, name), true
		}
	}
	if !changed {
		return cluster, false, nil
	}
	out := cluster.DeepCopy()
	return out, true, unstructured.SetNestedStringSlice(out.Object, have, "spec", certificatesField, serverAltDNSNamesField)
}
