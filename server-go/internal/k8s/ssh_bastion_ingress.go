package k8s

import networkingv1 "k8s.io/api/networking/v1"

const (
	sshBastionPostgresPolicy = "database-postgres-from-ssh-bastion"
	sshBastionMySQLPolicy    = "database-mysql-from-ssh-bastion"
)

func (c *Client) WithSSHBastion(on bool) *Client {
	configured := *c
	configured.sshBastion = on
	return &configured
}

func namespaceFencePolicies(namespace string, _ bool) []*networkingv1.NetworkPolicy {
	return []*networkingv1.NetworkPolicy{buildNamespaceDefaultDenyPolicy(namespace), buildNamespaceIsolationPolicy(namespace)}
}
