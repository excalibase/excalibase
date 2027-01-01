package service

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// authoritySecrets answers each cluster's authority and records what was read.
type authoritySecrets struct {
	*k8s.MockClient
	err error
	// failures is how many reads fail before the cluster answers again.
	failures int
	read     []string
}

func (s *authoritySecrets) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	s.read = append(s.read, namespace+"/"+name)
	if s.err != nil {
		return nil, s.err
	}
	if s.failures > 0 {
		s.failures--
		return nil, errors.New("the cluster does not answer yet")
	}
	return s.MockClient.GetSecret(ctx, namespace, name)
}

func onKubernetes(inst *domain.DatabaseInstance) {
	inst.DBType, inst.Infra = domain.PostgreSQL, domain.NewInfraNames(inst.ProjectID)
}

func authorityFixture(t *testing.T) (*AppEnvResolver, *fakestore.Instances, *authoritySecrets) {
	t.Helper()
	resolver, _, instances := resolverFixture()
	onKubernetes(instances.Items[resolverProject])
	secrets := &authoritySecrets{MockClient: k8s.NewMockClient()}
	resolver.SetDatabaseCAs(secrets)
	return resolver, instances, secrets
}

func certificatesIn(t *testing.T, text []byte) []*x509.Certificate {
	t.Helper()
	var found []*x509.Certificate
	for block, rest := pem.Decode(text); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			t.Fatalf("an app was given a %s", block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, cert)
	}
	return found
}

func TestDatabaseCAsIsTheClustersAuthorityWithoutItsKeyAndForYears(t *testing.T) {
	resolver, _, secrets := authorityFixture(t)
	got, err := resolver.DatabaseCAs(resolverProject, []string{resolverDatabase, ""})
	if err != nil {
		t.Fatal(err)
	}
	certificates := certificatesIn(t, got)
	if len(certificates) != 1 {
		t.Fatalf("%d certificates, want the one database's", len(certificates))
	}
	operator := certificatesIn(t, k8s.MockClusterCA()[clusterCACertKey])[0]
	if !bytes.Equal(certificates[0].RawSubjectPublicKeyInfo, operator.RawSubjectPublicKeyInfo) {
		t.Error("it is not the cluster's own authority")
	}
	if certificates[0].NotAfter.Before(time.Now().AddDate(1, 0, 0)) {
		t.Errorf("it ends on %s, under an app that keeps running", certificates[0].NotAfter)
	}
	if want := []string{"org1-proj-res1/" + resolverProject + "-postgres-ca"}; !slices.Equal(secrets.read, want) {
		t.Errorf("read %v, want %v", secrets.read, want)
	}
}

func TestDatabaseCAsAreOnlyForPostgresOnKubernetes(t *testing.T) {
	for name, edit := range map[string]func(*domain.DatabaseInstance){
		"MySQL":         func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"a single host": func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeDocker },
		"no TLS":        func(i *domain.DatabaseInstance) { i.SSLMode = domain.SSLModeDisable },
	} {
		resolver, instances, secrets := authorityFixture(t)
		edit(instances.Items[resolverProject])
		got, err := resolver.DatabaseCAs(resolverProject, []string{resolverDatabase})
		if err != nil || len(got) != 0 || len(secrets.read) != 0 {
			t.Errorf("%s: %q (%v), read %v; want none", name, got, err, secrets.read)
		}
	}
	resolver, _, _ := resolverFixture()
	if got, err := resolver.DatabaseCAs(resolverProject, []string{resolverDatabase}); err != nil || got != nil {
		t.Errorf("without a cluster: %q (%v)", got, err)
	}
}

func TestDatabaseCAsGoesOnWithoutAMissingAuthorityButNotWithoutAnAnswer(t *testing.T) {
	for name, edit := range map[string]func(*authoritySecrets){
		"missing": func(s *authoritySecrets) { s.NoClusterCA = true },
		"broken": func(s *authoritySecrets) {
			s.Secrets["org1-proj-res1/"+resolverProject+"-postgres-ca"] = map[string][]byte{clusterCACertKey: []byte("x")}
		},
	} {
		resolver, _, secrets := authorityFixture(t)
		edit(secrets)
		if got, err := resolver.DatabaseCAs(resolverProject, []string{resolverDatabase}); err != nil || len(got) != 0 {
			t.Errorf("%s: %q (%v), want a deploy without the file", name, got, err)
		}
	}
	resolver, _, secrets := authorityFixture(t)
	secrets.err = errors.New("the cluster does not answer")
	if _, err := resolver.DatabaseCAs(resolverProject, []string{resolverDatabase}); err == nil || strings.Contains(err.Error(), "does not answer") {
		t.Errorf("%v, want an error in our own words", err)
	}
}

func TestDatabaseCAsOfAContainersDatabasesAndNeverAnotherProjects(t *testing.T) {
	resolver, f := containerResolverWith(t, true)
	for _, inst := range f.instances.Items {
		onKubernetes(inst)
	}
	secrets := &authoritySecrets{MockClient: k8s.NewMockClient()}
	resolver.SetDatabaseCAs(secrets)
	first := f.instances.Items[appDBFirst].DatabaseName
	got, err := resolver.DatabaseCAs(appDBFirst, []string{first, appDBOrders, first})
	if err != nil || len(certificatesIn(t, got)) != 2 || len(secrets.read) != 2 {
		t.Fatalf("%d certificates (%v), read %v; want one for each of the two databases", len(certificatesIn(t, got)), err, secrets.read)
	}
	secrets.read = nil
	if got, err := resolver.DatabaseCAs(appDBFirst, []string{appDBBilling}); err == nil || len(secrets.read) != 0 {
		t.Errorf("another project's database: %q, read %v", got, secrets.read)
	}
}

func authorityMounted(workload *k8s.AppWorkload) bool {
	return slices.ContainsFunc(workload.Deployment.Spec.Template.Spec.Containers[0].VolumeMounts,
		func(m corev1.VolumeMount) bool { return m.MountPath == "/.excalibase" })
}

func nodeCASet(workload *k8s.AppWorkload) bool {
	return slices.ContainsFunc(workload.Deployment.Spec.Template.Spec.Containers[0].Env,
		func(v corev1.EnvVar) bool { return v.Name == "NODE_EXTRA_CA_CERTS" })
}

func TestDeployApp_GivesTheAuthorityOfItsDatabase(t *testing.T) {
	for name, c := range map[string]struct {
		reader    *fakeVolumeReader
		mount     bool
		nodeCASet bool
	}{
		"an ordinary image":              {&fakeVolumeReader{digest: resolvedDigest}, true, true},
		"an image with its own variable": {&fakeVolumeReader{digest: resolvedDigest, env: []string{"NODE_EXTRA_CA_CERTS"}}, true, false},
		"an image nobody read":           {nil, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, kube, _, app := envDeployFixture(t)
			onKubernetes(svc.instances.(*fakestore.Instances).Items[app.ProjectID])
			svc.resolver.(*AppEnvResolver).SetDatabaseCAs(kube)
			if c.reader != nil {
				svc.SetImageVolumes(c.reader)
			}
			if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
				t.Fatal(err)
			}
			workload := kube.AppWorkloads[rolloutKey(app, testDeployNamespace)]
			if authorityMounted(workload) != c.mount || nodeCASet(workload) != c.nodeCASet {
				t.Errorf("file %v, variable %v; want %v, %v", authorityMounted(workload), nodeCASet(workload), c.mount, c.nodeCASet)
			}
		})
	}
}

// A version that served comes back even while its authority cannot be read.
func TestRestoringAVersionDoesNotNeedTheAuthority(t *testing.T) {
	svc, _, kube, _, app := envDeployFixture(t)
	onKubernetes(svc.instances.(*fakestore.Instances).Items[app.ProjectID])
	svc.SetImageVolumes(&fakeVolumeReader{digest: resolvedDigest})
	secrets := &authoritySecrets{MockClient: kube}
	svc.resolver.(*AppEnvResolver).SetDatabaseCAs(secrets)
	previous := &apphost.Deploy{ID: "dep-before", AppID: app.ID, ProjectID: app.ProjectID, Revision: 1, Config: apphost.ConfigFromApp(app)}
	failed := &apphost.Deploy{ID: "dep-failed", AppID: app.ID, ProjectID: app.ProjectID, Revision: 2, Config: previous.Config}
	restore := func() *k8s.AppWorkload {
		workload, err := svc.renderRestore(context.Background(), app, failed, previous, 1, testDeployNamespace)
		if err != nil {
			t.Fatal(err)
		}
		return workload
	}
	if !authorityMounted(restore()) {
		t.Error("the version put back lacks the file")
	}
	secrets.failures = 1
	if !authorityMounted(restore()) {
		t.Error("one failed read took the file from the version that serves")
	}
	secrets.err = errors.New("the cluster does not answer")
	if authorityMounted(restore()) {
		t.Error("a file nobody could read was mounted")
	}
}
