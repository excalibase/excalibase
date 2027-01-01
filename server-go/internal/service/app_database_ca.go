package service

import (
	"context"
	"log"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// databaseCATimeout bounds reading one database's authority while an app deploys.
const databaseCATimeout = 10 * time.Second

// secretReader reads a Secret of the cluster the databases run in.
type secretReader interface {
	GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, error)
}

// SetDatabaseCAs lets apps get the authority of their databases' certificates; without it they get none.
func (r *AppEnvResolver) SetDatabaseCAs(secrets secretReader) { r.secrets = secrets }

var _ k8s.DatabaseCAResolver = (*AppEnvResolver)(nil)

// DatabaseCAs finds each database as its login is found, so an app gets no authority of a database it may not read.
// Only Postgres on Kubernetes has one: a single host's serves no TLS. A cluster whose authority is missing or
// unreadable gives none, and the app deploys as before; a cluster that does not answer is an error.
func (r *AppEnvResolver) DatabaseCAs(projectID string, databases []string) ([]byte, error) {
	if r.secrets == nil {
		return nil, nil
	}
	var all []byte
	seen := map[string]bool{}
	for _, name := range databases {
		inst, err := r.appDatabase(projectID, name)
		if err != nil {
			return nil, err
		}
		if seen[inst.ProjectID] || !hasOwnCA(inst) {
			continue
		}
		seen[inst.ProjectID] = true
		authority, err := r.databaseCA(inst)
		if err != nil {
			return nil, err
		}
		all = append(all, authority...)
	}
	return all, nil
}

// databaseCAOptions asks for the authorities of an app whose image was read. An image nobody read may set
// Node's variable itself, so it gets none.
func databaseCAOptions(declared imagedigest.Declared, readDigest string) *k8s.DatabaseCAOptions {
	if readDigest == "" {
		return nil
	}
	return &k8s.DatabaseCAOptions{ImageEnv: declared.Env}
}

// hasOwnCA is true for a Postgres cluster of the operator, which signs its server certificate itself.
func hasOwnCA(inst *domain.DatabaseInstance) bool {
	onKubernetes := inst.DeploymentMode == "" || inst.DeploymentMode == domain.ModeK8s
	return inst.DBType == domain.PostgreSQL && onKubernetes && inst.SSLMode != domain.SSLModeDisable
}

func (r *AppEnvResolver) databaseCA(inst *domain.DatabaseInstance) ([]byte, error) {
	if err := inst.Infra.Validate(); err != nil {
		log.Printf("ERROR: app env: database %s has no usable infrastructure names, its apps get no certificate authority: %v", inst.ProjectID, err)
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), databaseCATimeout)
	defer cancel()
	secret, err := r.secrets.GetSecret(ctx, inst.Namespace, inst.Infra.PostgresCASecret())
	if err != nil && !apierrors.IsNotFound(err) {
		log.Printf("ERROR: app env: read the certificate authority of database %s: %v", inst.ProjectID, err)
		return nil, domain.Say("could not read the certificate authority of the project's database")
	}
	var authority []byte
	if err == nil {
		authority, err = tenantcert.LongLivedCA(tenantcert.CA{CertPEM: secret[clusterCACertKey], KeyPEM: secret[clusterCAKeyKey]}, time.Now())
	}
	if err != nil {
		log.Printf("ERROR: app env: database %s has no usable certificate authority, its apps deploy without it: %v", inst.ProjectID, err)
		return nil, nil
	}
	return authority, nil
}
