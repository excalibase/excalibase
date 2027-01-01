package service

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// A read replica checks its source's server certificate with a copy of the source's authority in its own namespace.
// The operator renews the original every few months with the same key and knows nothing of the copy. So the build
// and the renewal pass both write one that lasts for years (EXC-1600).

// errReplicaAuthority marks a failed renewal of a replica's copy, which stops something else than a primary's does.
var errReplicaAuthority = errors.New("the read replica's copy of its source's certificate authority")

// sourceAuthority reads the authority that signs the source's server certificate.
func sourceAuthority(ctx context.Context, kube k8s.KubeClient, source *domain.DatabaseInstance) (tenantcert.CA, error) {
	secret, err := kube.GetSecret(ctx, source.Namespace, source.Infra.PostgresCASecret())
	if err != nil {
		return tenantcert.CA{}, fmt.Errorf("read the source's CA certificate: %w", err)
	}
	return tenantcert.CA{CertPEM: secret[clusterCACertKey], KeyPEM: secret[clusterCAKeyKey]}, nil
}

// renewReplicaAuthority gives the replica a lasting copy unless it holds one. renewalTimeout bounds the whole
// replica, so a cluster that does not answer about it leaves the others their turn.
func (r *RoleCertificateRenewer) renewReplicaAuthority(pass context.Context, replica *domain.DatabaseInstance) (bool, error) {
	ctx, cancel := context.WithTimeout(pass, renewalTimeout)
	defer cancel()
	source, err := foundProject(r.cfg.Instances, replica.SourceProjectID)
	if err != nil {
		return false, fmt.Errorf("%w: find the source: %w", errReplicaAuthority, err)
	}
	authority, err := sourceAuthority(ctx, r.cfg.Kube, source)
	if err != nil {
		return false, fmt.Errorf(wrappedPair, errReplicaAuthority, err)
	}
	renewed, err := r.writeLastingCopy(ctx, replica, authority)
	if apierrors.IsNotFound(err) {
		// A promotion or a deletion took the replica's Secret away, and it is not made again.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf(wrappedPair, errReplicaAuthority, err)
	}
	return renewed, nil
}

func (r *RoleCertificateRenewer) writeLastingCopy(ctx context.Context, replica *domain.DatabaseInstance, authority tenantcert.CA) (bool, error) {
	name := replicaSecretsOf(replica).ca
	held, err := r.cfg.Kube.GetSecret(ctx, replica.Namespace, name)
	if err != nil {
		return false, fmt.Errorf("read the copy: %w", err)
	}
	lasts, err := tenantcert.Vouches(held[cnpgCAKey], authority, r.cfg.Now())
	if err != nil {
		return false, fmt.Errorf("the source's CA Secret: %w", err)
	}
	if lasts {
		return false, nil
	}
	lasting, err := tenantcert.LongLivedCA(authority, r.cfg.Now())
	if err != nil {
		return false, err
	}
	if err := r.cfg.Kube.UpdateReloadedSecret(ctx, replica.Namespace, name, map[string][]byte{cnpgCAKey: lasting}); err != nil {
		return false, fmt.Errorf("write the copy: %w", err)
	}
	return true, nil
}

// renewalConsequence says what stops when a failed renewal stays failed.
func renewalConsequence(cause error) string {
	if errors.Is(cause, errReplicaAuthority) {
		return "The replica stops receiving changes some time after the copy it holds has expired, and goes on answering with old data"
	}
	return "platform logins fail once the current certificate expires"
}
