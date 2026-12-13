package k8s

import "k8s.io/client-go/kubernetes"

// Clientset is the typed Kubernetes API the client wraps.
func (c *Client) Clientset() kubernetes.Interface { return c.clientset }
