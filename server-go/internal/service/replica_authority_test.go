package service

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
)

// EXC-1600: a read replica checks its source with a copy of the source's certificate authority. The renewal pass
// keeps that copy valid for years.

func mockAuthority() tenantcert.CA {
	secret := k8s.MockClusterCA()
	return tenantcert.CA{CertPEM: secret["ca.crt"], KeyPEM: secret["ca.key"]}
}

func lastingCopy(t *testing.T, ca tenantcert.CA, now time.Time) []byte {
	t.Helper()
	kept, err := tenantcert.LongLivedCA(ca, now)
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func copyEnds(t *testing.T, certificate []byte) time.Time {
	t.Helper()
	block, _ := pem.Decode(certificate)
	if block == nil {
		t.Fatalf("no certificate in %q", certificate)
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.NotAfter
}

// anotherAuthority has the cluster authority's name and a key of its own, as when the Secret was made again.
func anotherAuthority(t *testing.T) map[string][]byte {
	t.Helper()
	block, _ := pem.Decode(k8s.MockClusterCA()["ca.crt"])
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert.SignatureAlgorithm, cert.SubjectKeyId, cert.AuthorityKeyId = x509.UnknownSignatureAlgorithm, nil, nil
	cert.PublicKey = key.Public()
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"ca.key": pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	}
}

// replicaPass is a source with replicas that hold the short copy their build once made.
type replicaPass struct {
	*renewalHarness
	source   *domain.DatabaseInstance
	replicas []*domain.DatabaseInstance
}

func newReplicaPass(t *testing.T, replicas int) *replicaPass {
	t.Helper()
	h := newRenewalHarness(t, "ACTIVE")
	if err := h.store.Delete(renewProject); err != nil {
		t.Fatal(err)
	}
	h.addPassSource(t)
	source, err := h.store.FindByProjectID(passSource)
	if err != nil {
		t.Fatal(err)
	}
	p := &replicaPass{renewalHarness: h, source: source}
	for i := range replicas {
		id := fmt.Sprintf("replica-%03d", i)
		row := &domain.DatabaseInstance{ProjectID: id, Namespace: "ns-" + id, DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s,
			Status: string(domain.StatusActive), Kind: domain.KindReadReplica, SourceProjectID: passSource, Infra: domain.NewInfraNames(id)}
		if err := h.store.Create(row); err != nil {
			t.Fatal(err)
		}
		p.replicas = append(p.replicas, row)
		h.kube.Secrets[p.copyOf(i)] = map[string][]byte{"ca.crt": k8s.MockClusterCA()["ca.crt"]}
	}
	return p
}

func (p *replicaPass) copyOf(i int) string {
	return p.replicas[i].Namespace + "/" + replicaSecretsOf(p.replicas[i]).ca
}

func (p *replicaPass) authoritySecret() string {
	return p.source.Namespace + "/" + p.source.Infra.PostgresCASecret()
}

func (p *replicaPass) certificate(i int) []byte { return p.kube.Secrets[p.copyOf(i)]["ca.crt"] }

// writes are the Secrets the passes wrote, and how.
func (p *replicaPass) writes() []string {
	return slices.DeleteFunc(slices.Clone(p.kube.Calls), func(call string) bool {
		return !strings.Contains(call, "Secret:") || strings.HasPrefix(call, "GetSecret:")
	})
}

func (p *replicaPass) mustLast(t *testing.T, i int) {
	t.Helper()
	if left := copyEnds(t, p.certificate(i)).Sub(p.now); left < 9*365*24*time.Hour {
		t.Errorf("the copy of %s ends in %s, want more than nine years", p.replicas[i].ProjectID, left)
	}
}

func TestRenewDue_GivesAReplicaALastingCopy(t *testing.T) {
	p := newReplicaPass(t, 1)
	authority := maps.Clone(p.kube.Secrets[p.authoritySecret()])

	report := p.renewer.RenewDue(context.Background())
	if report.Renewed != 1 || len(report.Failed) != 0 {
		t.Fatalf("report = %+v", report)
	}
	p.mustLast(t, 0)
	if held := p.kube.Secrets[p.copyOf(0)]; len(held) != 1 {
		t.Errorf("the replica holds more than the certificate: %d entries", len(held))
	}
	if !maps.EqualFunc(authority, p.kube.Secrets[p.authoritySecret()], slices.Equal) {
		t.Error("the source's own authority was changed")
	}
	// Written so that the operator carries it into the running pod.
	if want := []string{"UpdateReloadedSecret:" + p.copyOf(0)}; !slices.Equal(p.writes(), want) {
		t.Errorf("writes = %v, want %v", p.writes(), want)
	}
	if len(p.restarted) != 0 {
		t.Errorf("a watcher was restarted: %v", p.restarted)
	}
}

func TestRenewDue_ASecondPassWritesNothing(t *testing.T) {
	const many = 50
	p := newReplicaPass(t, many)
	if report := p.renewer.RenewDue(context.Background()); report.Renewed != many || len(report.Failed) != 0 {
		t.Fatalf("first pass = %+v", report)
	}
	if report := p.renewer.RenewDue(context.Background()); report.Renewed != 0 || len(report.Failed) != 0 {
		t.Fatalf("second pass = %+v", report)
	}
	if len(p.writes()) != many {
		t.Errorf("%d writes for %d replicas", len(p.writes()), many)
	}
}

func TestRenewDue_ACopyOfAnotherKeyIsReplaced(t *testing.T) {
	p := newReplicaPass(t, 1)
	p.renewer.RenewDue(context.Background())
	first := p.certificate(0)
	authority := anotherAuthority(t)
	p.kube.Secrets[p.authoritySecret()] = authority

	p.renewer.RenewDue(context.Background())
	if slices.Equal(first, p.certificate(0)) {
		t.Fatal("the source has a new key and the replica keeps the copy of the old one")
	}
	p.mustLast(t, 0)
	pair, _ := pem.Decode(p.certificate(0))
	source, _ := pem.Decode(authority["ca.crt"])
	kept, err := x509.ParseCertificate(pair.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	own, err := x509.ParseCertificate(source.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(kept.RawSubjectPublicKeyInfo, own.RawSubjectPublicKeyInfo) {
		t.Error("the new copy is not of the source's new key")
	}
}

func TestRenewDue_AnUnusableSourceAuthorityLeavesTheCopy(t *testing.T) {
	own, other := k8s.MockClusterCA(), anotherAuthority(t)
	for name, secret := range map[string]map[string][]byte{
		"empty":         {},
		"no key":        {"ca.crt": own["ca.crt"]},
		"cut short":     {"ca.crt": own["ca.crt"][:200], "ca.key": own["ca.key"]},
		"a foreign key": {"ca.crt": own["ca.crt"], "ca.key": other["ca.key"]},
	} {
		t.Run(name, func(t *testing.T) {
			p := newReplicaPass(t, 1)
			p.kube.Secrets[p.authoritySecret()] = secret
			before := p.certificate(0)

			report := p.renewer.RenewDue(context.Background())
			if report.failures[p.replicas[0].ProjectID] == nil {
				t.Errorf("nobody is told: %+v", report)
			}
			if !slices.Equal(before, p.certificate(0)) || len(p.writes()) != 0 {
				t.Errorf("the replica's copy was touched: %v", p.writes())
			}
		})
	}
}

// secretFaults answers about single Secrets as a cluster does when it is silent or when they were just deleted.
type secretFaults struct {
	k8s.KubeClient
	silent, goneBeforeWrite, refuseWrite string
}

func (k *secretFaults) GetSecret(ctx context.Context, namespace, name string) (map[string][]byte, error) {
	if namespace+"/"+name == k.silent {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return k.KubeClient.GetSecret(ctx, namespace, name)
}

func (k *secretFaults) UpdateReloadedSecret(ctx context.Context, namespace, name string, data map[string][]byte) error {
	switch namespace + "/" + name {
	case k.goneBeforeWrite:
		return apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, name)
	case k.refuseWrite:
		return errors.New("the cluster refused the write")
	}
	return k.KubeClient.UpdateReloadedSecret(ctx, namespace, name, data)
}

// A promotion and a deletion take the Secret away; a pass that read the row before never makes it again.
func TestRenewDue_LeavesAPromotedReplicasSecretAway(t *testing.T) {
	for name, gone := range map[string]func(p *replicaPass){
		"before the read": func(p *replicaPass) { delete(p.kube.Secrets, p.copyOf(0)) },
		"before the write": func(p *replicaPass) {
			p.renewer.cfg.Kube = &secretFaults{KubeClient: p.kube, goneBeforeWrite: p.copyOf(0)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newReplicaPass(t, 2)
			gone(p)
			report := p.renewer.RenewDue(context.Background())
			if len(report.Failed) != 0 || report.Renewed != 1 {
				t.Fatalf("report = %+v", report)
			}
			if want := []string{"UpdateReloadedSecret:" + p.copyOf(1)}; !slices.Equal(p.writes(), want) {
				t.Errorf("writes = %v, want %v", p.writes(), want)
			}
		})
	}
}

func TestRenewDue_ARefusedWriteIsReportedAndTriedAgain(t *testing.T) {
	p := newReplicaPass(t, 1)
	faults := &secretFaults{KubeClient: p.kube, refuseWrite: p.copyOf(0)}
	p.renewer.cfg.Kube = faults
	if report := p.renewer.RenewDue(context.Background()); len(report.Failed) != 1 || report.Renewed != 0 {
		t.Fatalf("report = %+v", report)
	}
	faults.refuseWrite = ""
	if report := p.renewer.RenewDue(context.Background()); len(report.Failed) != 0 || report.Renewed != 1 {
		t.Fatalf("next pass = %+v", report)
	}
	p.mustLast(t, 0)
}

func TestRenewDue_AReplicaWithoutItsSourceIsAnErrorNotACrash(t *testing.T) {
	p := newReplicaPass(t, 2)
	p.replicas[0].SourceProjectID = "proj-gone"
	if err := p.store.Update(p.replicas[0]); err != nil {
		t.Fatal(err)
	}
	report := p.renewer.RenewDue(context.Background())
	if err := report.failures[p.replicas[0].ProjectID]; !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("failure = %v, want the missing source named", err)
	}
	if report.Renewed != 1 {
		t.Errorf("the other replica was not served: %+v", report)
	}
	p.mustLast(t, 1)
}

// Only a replica whose cluster stands is visited: one being built, deleted or given up has nothing to keep.
func TestRenewDue_VisitsAPausedReplicaAndNoUnfinishedOne(t *testing.T) {
	for status, visited := range map[string]bool{
		string(domain.StatusActive): true, string(domain.StatusPaused): true,
		string(domain.StatusProvisioning): false, string(domain.StatusDeleting): false, replicaFailed: false,
	} {
		t.Run(status, func(t *testing.T) {
			p := newReplicaPass(t, 1)
			p.replicas[0].Status = status
			if err := p.store.Update(p.replicas[0]); err != nil {
				t.Fatal(err)
			}
			if report := p.renewer.RenewDue(context.Background()); (report.Renewed == 1) != visited || len(report.Failed) != 0 {
				t.Errorf("report = %+v, want visited = %v", report, visited)
			}
		})
	}
}

// namedFirst lists the rows by name: the silent ones stand before everybody who must still get their turn.
type namedFirst struct{ storage.InstanceStore }

func (s namedFirst) FindAll() ([]*domain.DatabaseInstance, error) {
	rows, err := s.InstanceStore.FindAll()
	slices.SortFunc(rows, func(a, b *domain.DatabaseInstance) int { return strings.Compare(a.ProjectID, b.ProjectID) })
	return rows, err
}

// newSilentPass gives the first replica a source of its own, listed before everybody else, and makes the logins of
// passSource due: its logins and two replicas stand behind the silent pair.
func newSilentPass(t *testing.T) (*replicaPass, *domain.DatabaseInstance) {
	t.Helper()
	p := newReplicaPass(t, 3)
	first := &domain.DatabaseInstance{ProjectID: "a-source", Namespace: "ns-a-source", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeK8s, Status: string(domain.StatusActive), Infra: domain.NewInfraNames("a-source")}
	p.fileLogins(t, first.ProjectID, p.now)
	p.fileLogins(t, passSource, p.now.Add(-tenantcert.Validity))
	if err := p.store.Delete(p.replicas[0].ProjectID); err != nil {
		t.Fatal(err)
	}
	p.replicas[0].ProjectID, p.replicas[0].SourceProjectID = "b-replica", first.ProjectID
	for _, row := range []*domain.DatabaseInstance{first, p.replicas[0]} {
		if err := p.store.Create(row); err != nil {
			t.Fatal(err)
		}
	}
	p.renewer.cfg.Instances = namedFirst{p.store}
	return p, first
}

func TestRenewDue_ASilentClusterDoesNotStopTheOthers(t *testing.T) {
	// passes runs one pass over the silent Secret on a clock that does not wait.
	passes := func(t *testing.T, p *replicaPass, silent string, failures int) {
		p.renewer.cfg.Kube = &secretFaults{KubeClient: p.kube, silent: silent}
		synctest.Test(t, func(t *testing.T) {
			// The outer limit ends a pass that has none of its own, so this test fails instead of hanging.
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			start := time.Now()
			report := p.renewer.RenewDue(ctx)
			if took, want := time.Since(start), time.Duration(failures)*renewalTimeout; took != want {
				t.Errorf("the pass took %s, want %s", took, want)
			}
			if len(report.Failed) != failures || report.Renewed != 3 {
				t.Errorf("report = %+v", report)
			}
		})
		p.mustLast(t, 1)
		p.mustLast(t, 2)
	}
	t.Run("about the replica's copy", func(t *testing.T) {
		p, _ := newSilentPass(t)
		passes(t, p, p.copyOf(0), 1)
	})
	t.Run("about the source's authority", func(t *testing.T) {
		p, source := newSilentPass(t)
		passes(t, p, source.Namespace+"/"+source.Infra.PostgresCASecret(), 2)
	})
}

func TestReplicaFailureIsToldAsWhatItIs(t *testing.T) {
	p := newReplicaPass(t, 1)
	p.kube.Secrets[p.authoritySecret()] = map[string][]byte{}
	alerts := NewAlertingService(t.TempDir())
	p.renewer.SetAlerts(alerts, nil, time.Hour)
	p.renewer.RenewDue(context.Background())
	p.now = p.now.Add(2 * time.Hour)
	report := p.renewer.RenewDue(context.Background())

	told := map[string]string{}
	for _, alert := range alerts.GetActiveAlerts() {
		told[strings.TrimPrefix(alert.Metric, roleCertMetricPrefix)] = alert.Message
	}
	replica, primary := told[p.replicas[0].ProjectID], told[passSource]
	if !strings.Contains(replica, "read replica "+p.replicas[0].ProjectID) || !strings.Contains(replica, "stops receiving changes") || strings.Contains(replica, "watcher") {
		t.Errorf("the replica's alert: %q", replica)
	}
	if !strings.Contains(primary, "CDC watcher of project "+passSource) {
		t.Errorf("the source's alert: %q", primary)
	}
	for _, c := range []struct{ project, want string }{
		{p.replicas[0].ProjectID, "stops receiving changes"}, {passSource, "platform logins fail"},
	} {
		if got := renewalConsequence(report.failures[c.project]); !strings.Contains(got, c.want) {
			t.Errorf("the log says of %s: %q, want %q", c.project, got, c.want)
		}
	}
}
