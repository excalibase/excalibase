//go:build live

package k8s

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	trustNamespace = "org1-proj2"
	trustDatabase  = "db-rw"
	// nodeVerifies opens TLS to the database as Node's Postgres clients do, and checks the server with Node's own roots.
	nodeVerifies = `const net=require('net'),tls=require('tls'),u=new URL(process.env.DATABASE_URL);
const s=net.connect(u.port,u.hostname,()=>s.write(Buffer.from([0,0,0,8,4,210,22,47])));
s.on('error',e=>{console.log(e.message);process.exit(1)});
s.once('data',()=>{const c=tls.connect({socket:s,servername:u.hostname},()=>{console.log('verified as '+process.getuid());process.exit(0)});
c.on('error',e=>{console.log(e.message);process.exit(1)})});`
	// asNode runs it as the image's ordinary user.
	asNode = `su -s /bin/sh node -c 'node -e "$CHECK"'`
)

// trustingResolver also hands out the database's authority.
type trustingResolver struct {
	staticResolver
	authority []byte
}

func (r trustingResolver) DatabaseCAs(string, []string) ([]byte, error) { return r.authority, nil }

func signed(t *testing.T, template, parent *x509.Certificate, key, parentKey *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.CreateCertificate(rand.Reader, template, parent, &key.PublicKey, parentKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func newECKey(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// startTLSDatabase runs Postgres with a certificate made as the operator makes one, its chain included, and takes
// passwords over TLS only. It answers the authority an app is given.
func (g *gvisorCluster) startTLSDatabase(t *testing.T) []byte {
	t.Helper()
	ctx := context.Background()
	start, end := time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	caKey, caKeyPEM := newECKey(t)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "db", OrganizationalUnit: []string{trustNamespace}},
		NotBefore: start, NotAfter: end, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caPEM := signed(t, ca, ca, caKey, caKey)
	key, keyPEM := newECKey(t)
	server := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: trustDatabase}, NotBefore: start, NotAfter: end,
		DNSNames: []string{trustDatabase, trustDatabase + "." + trustNamespace + ".svc.cluster.local"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	serverPEM := append(signed(t, server, ca, key, caKey), caPEM...)
	if err := g.client.CreateSecret(ctx, trustNamespace, "db-tls", map[string][]byte{"tls.crt": serverPEM, "tls.key": keyPEM}); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"app": "db"}
	script := `mkdir -p /certs && cp /tls/tls.* /certs/ && chown -R postgres /certs && chmod 600 /certs/tls.key
printf 'local all all trust\nhostssl all all all scram-sha-256\nhostnossl all all all reject\n' > /certs/hba.conf
exec docker-entrypoint.sh postgres -c ssl=on -c ssl_cert_file=/certs/tls.crt -c ssl_key_file=/certs/tls.key -c hba_file=/certs/hba.conf`
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: trustNamespace, Labels: labels}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "db", Image: testimages.Postgres16Alpine, Command: []string{"sh", "-c", script},
			Env:            []corev1.EnvVar{{Name: "POSTGRES_USER", Value: "owner"}, {Name: "POSTGRES_PASSWORD", Value: "pw"}, {Name: "POSTGRES_DB", Value: "app"}},
			ReadinessProbe: &corev1.Probe{PeriodSeconds: 2, ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"pg_isready", "-h", "127.0.0.1"}}}},
			VolumeMounts:   []corev1.VolumeMount{{Name: "tls", MountPath: "/tls"}}}},
		Volumes: []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "db-tls"}}}}}}
	if _, err := g.clientset.CoreV1().Pods(trustNamespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: trustDatabase, Namespace: trustNamespace},
		Spec: corev1.ServiceSpec{Selector: labels, Ports: []corev1.ServicePort{{Port: postgresPortNumber, TargetPort: intstr.FromInt32(postgresPortNumber)}}}}
	if _, err := g.clientset.CoreV1().Services(trustNamespace).Create(ctx, service, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the database is ready", 4*time.Minute, func() bool {
		current, err := g.clientset.CoreV1().Pods(trustNamespace).Get(ctx, pod.Name, metav1.GetOptions{})
		return err == nil && podReady(*current)
	})
	authority, err := tenantcert.LongLivedCA(tenantcert.CA{CertPEM: caPEM, KeyPEM: caKeyPEM}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return authority
}

func trustApp(name, image string, preDeploy string) *apphost.App {
	app := liveApp(name, image, 8080)
	check := nodeVerifies
	app.Env = []apphost.EnvVar{
		{Name: "DATABASE_URL", Kind: apphost.KindReference, Reference: &apphost.ReferenceTarget{SourceKind: apphost.SourceDatabase, SourceName: "app", Variable: "DATABASE_URL"}},
		{Name: "CHECK", Kind: apphost.KindLiteral, Value: &check},
	}
	app.Args = []string{"node", "-e", "require('http').createServer((q,r)=>r.end('up')).listen(8080)"}
	app.PreDeployCommand = []string{"sh", "-c", preDeploy}
	return app
}

// preDeploy runs the app's command as its first deploy does: nothing of the app is in the cluster yet.
func (g *gvisorCluster) preDeploy(t *testing.T, app *apphost.App, resolver Resolver, opts AppRenderOptions) PreDeployResult {
	t.Helper()
	workload, err := RenderPreDeploy(trustNamespace, app, resolver, opts)
	if err != nil {
		t.Fatal(err)
	}
	result, err := g.client.RunPreDeploy(context.Background(), trustNamespace, workload, 3*time.Minute)
	if err != nil {
		t.Fatalf("pre-deploy of %s: %v", app.Name, err)
	}
	t.Logf("%s: exit %d, timed out %v, %s%s", app.Name, result.ExitCode, result.TimedOut, result.Failure, result.Output)
	return result
}

// Node.js checks a database's certificate and knows no authority of ours: with the file it connects, under gVisor, with a
// read-only root and as an ordinary user, already in the pre-deploy command of a first deploy.
// Run with: go test ./internal/k8s/ -tags=live -run TestK3sAppDatabaseAuthority -v -timeout 30m
func TestK3sAppDatabaseAuthority(t *testing.T) {
	g := startGVisorK3s(t, gvisorPlatformSystrap)
	g.createNamespace(t, trustNamespace)
	resolver := trustingResolver{authority: g.startTLSDatabase(t)}
	opts := AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, EnvRevision: "1", DeployID: liveDeployID}
	trusting := opts
	trusting.DatabaseCA = &DatabaseCAOptions{}

	t.Run("without the file Node refuses the database", func(t *testing.T) {
		result := g.preDeploy(t, trustApp("plain", testimages.Node24Alpine, asNode), resolver, opts)
		if result.ExitCode == 0 || !strings.Contains(result.Output, "self-signed certificate") {
			t.Fatalf("result %+v: this cluster does not show what the file is for", result)
		}
	})
	t.Run("a client that does not check still connects", func(t *testing.T) {
		result := g.preDeploy(t, trustApp("psql", testimages.Postgres16Alpine, `psql "$DATABASE_URL" -Atc "select 'answer '||42"`), resolver, trusting)
		if result.ExitCode != 0 || !strings.Contains(result.Output, "answer 42") {
			t.Fatalf("result %+v", result)
		}
	})
	app := trustApp("web", testimages.Node24Alpine, asNode)
	t.Run("the command of a first deploy connects", func(t *testing.T) {
		result := g.preDeploy(t, app, resolver, trusting)
		if result.ExitCode != 0 || !strings.Contains(result.Output, "verified as 1000") {
			t.Fatalf("result %+v", result)
		}
	})
	g.runsAndSurvivesTheUndo(t, app, resolver, trusting)
}

// runsAndSurvivesTheUndo deploys the app, and then starts a pod of this version again after an older server wrote the
// app's Secret, which has no such key.
func (g *gvisorCluster) runsAndSurvivesTheUndo(t *testing.T, app *apphost.App, resolver Resolver, opts AppRenderOptions) {
	ctx := context.Background()
	workload, err := RenderAppWorkload(trustNamespace, app, resolver, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.client.ApplyAppWorkload(ctx, trustNamespace, workload); err != nil {
		t.Fatal(err)
	}
	if err := g.client.WaitForAppRollout(ctx, trustNamespace, AppObjectName(app.Name), liveDeployID, 4*time.Minute); err != nil {
		t.Fatal(err)
	}
	pod := g.appPod(t, trustNamespace, app.Name)
	if got := g.exec(t, pod, asNode+" 2>&1; true"); !strings.Contains(got, "verified as 1000") {
		t.Fatalf("the running app: %s", got)
	}

	secrets := g.clientset.CoreV1().Secrets(trustNamespace)
	stored, err := secrets.Get(ctx, AppEnvSecretName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	delete(stored.Data, databaseCAKey)
	if _, err := secrets.Update(ctx, stored, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := g.clientset.CoreV1().Pods(trustNamespace).Delete(ctx, pod.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	// Between the delete and the new pod there is none, which appPod does not wait out.
	var restarted corev1.Pod
	eventually(t, "a pod of this version starts without the key", 3*time.Minute, func() bool {
		pods, err := g.clientset.CoreV1().Pods(trustNamespace).List(ctx,
			metav1.ListOptions{LabelSelector: "excalibase.io/app=" + AppObjectName(app.Name)})
		if err != nil {
			t.Fatal(err)
		}
		for _, current := range pods.Items {
			if current.DeletionTimestamp == nil && current.Name != pod.Name && podReady(current) {
				restarted = current
				return true
			}
		}
		return false
	})
	if got := g.exec(t, restarted, asNode+" 2>&1; true"); !strings.Contains(got, "self-signed certificate") {
		t.Errorf("without the key the app runs as it did before there was a file, got %s", got)
	}
}
