package k8s

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// cnpgReloadLabel makes CloudNativePG act on a change of a Secret it does not own; without it the change waits for
// the next event of the cluster.
const cnpgReloadLabel = "cnpg.io/reload"

// UpdateReloadedSecret replaces a Secret's data and labels it for the operator. See KubeClient.
func (c *Client) UpdateReloadedSecret(ctx context.Context, namespace, name string, data map[string][]byte) error {
	secrets := c.clientset.CoreV1().Secrets(namespace)
	secret, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	metav1.SetMetaDataLabel(&secret.ObjectMeta, cnpgReloadLabel, "true")
	secret.Data = data
	_, err = secrets.Update(ctx, secret, metav1.UpdateOptions{})
	return err
}
