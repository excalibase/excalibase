package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

type nullNetStore struct{}

func (nullNetStore) AppendNetSamples(context.Context, []netmeter.Sample) error { return nil }
func (nullNetStore) PruneNetSamples(context.Context, time.Time) error          { return nil }

type nullCluster struct{}

func (nullCluster) Nodes(context.Context) ([]netmeter.Node, error)     { return nil, nil }
func (nullCluster) AppPods(context.Context) ([]netmeter.AppPod, error) { return nil, nil }

func netMeterConfig(t *testing.T, mode, flag string) config.AppConfig {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	t.Setenv("PROVISIONER_MODE", mode)
	t.Setenv("FEATURE_NETMETER", flag)
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	return config.Load()
}

func TestNetMeterSampler_OffWhileTheFlagIsOff(t *testing.T) {
	t.Setenv("NETMETER_KUBELET_CA_FILE", writeTestCA(t))
	cfg := netMeterConfig(t, "", "")
	if netMeterSampler(cfg, nullNetStore{}, nullCluster{}) != nil {
		t.Fatal("flag off: nothing is built, nothing is read")
	}
}

func TestNetMeterSampler_KubernetesNeedsAUsableKubeletCA(t *testing.T) {
	t.Setenv("NETMETER_KUBELET_CA_FILE", filepath.Join(t.TempDir(), "missing.crt"))
	cfg := netMeterConfig(t, "", "true")
	if netMeterSampler(cfg, nullNetStore{}, nullCluster{}) != nil {
		t.Fatal("no CA file: the meter stays off, it never falls back to an unverified client")
	}
}

func TestNetMeterSampler_KubernetesWithCAAndCluster(t *testing.T) {
	t.Setenv("NETMETER_KUBELET_CA_FILE", writeTestCA(t))
	cfg := netMeterConfig(t, "", "true")
	if netMeterSampler(cfg, nullNetStore{}, nullCluster{}) == nil {
		t.Fatal("flag on with a CA and a cluster client: the meter runs")
	}
	if netMeterSampler(cfg, nullNetStore{}, nil) != nil {
		t.Fatal("no cluster client: off")
	}
	if netMeterSampler(cfg, struct{}{}, nullCluster{}) != nil {
		t.Fatal("a store without the metering tables: off")
	}
}

type ownedNetStore struct{ nullNetStore }

func (ownedNetStore) ProjectOwners(context.Context) (map[string]netmeter.Owner, error) {
	return nil, nil
}

func TestNetMeterSampler_StampsOwnersWhenTheStoreCanNameThem(t *testing.T) {
	t.Setenv("NETMETER_KUBELET_CA_FILE", writeTestCA(t))
	cfg := netMeterConfig(t, "", "true")
	stamping := netMeterSampler(cfg, ownedNetStore{}, nullCluster{}).(*netmeter.Meter)
	plain := netMeterSampler(cfg, nullNetStore{}, nullCluster{}).(*netmeter.Meter)
	if !stamping.StampsOwners() || plain.StampsOwners() {
		t.Fatalf("stamping %v, plain %v", stamping.StampsOwners(), plain.StampsOwners())
	}
	var _ netmeter.Owners = (*postgres.Store)(nil)
}

func TestNetMeterSampler_SingleHostNeedsNoKubelet(t *testing.T) {
	cfg := netMeterConfig(t, "docker", "true")
	if netMeterSampler(cfg, nullNetStore{}, nil) == nil {
		t.Fatal("single host meters from the engine")
	}
}

func TestMetricsLoopRuns_OnASingleHostWithOrWithoutTheMeter(t *testing.T) {
	for _, meter := range []string{"true", ""} {
		if !metricsLoopRuns(netMeterConfig(t, "docker", meter), nil) {
			t.Fatalf("the loop that samples must run on a single host (netmeter=%q)", meter)
		}
	}
	if metricsLoopRuns(netMeterConfig(t, "kubernetes", ""), nil) {
		t.Fatal("and not run where nothing needs it: no Kubernetes client, no meter")
	}
}

// writeTestCA writes a throwaway self-signed CA certificate, only parsed.
func writeTestCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// EXC-844: the top-egress card follows the meter that actually started, not the
// bare flag, and nothing about it depends on host monitoring.
func TestNetMeter_TopEgressSourceFollowsTheMeterAcrossHostMetricsAndNetMeter(t *testing.T) {
	for _, hostMetrics := range []string{"", "true"} {
		for _, netMeter := range []string{"", "true"} {
			t.Run("hostmetrics="+hostMetrics+" netmeter="+netMeter, func(t *testing.T) {
				netMeterStarted.Store(false)
				t.Setenv("FEATURE_HOSTMETRICS", hostMetrics)
				cfg := netMeterConfig(t, "docker", netMeter)
				sampler := netMeterSampler(cfg, nullNetStore{}, nil)
				if (sampler != nil) != (netMeter == "true") {
					t.Fatalf("meter built = %v with netmeter=%q", sampler != nil, netMeter)
				}
				console := postgres.NewAdminConsole(nil).WithNetSamples(netMeterRunning)
				if console.ReadsNetSamples() != (netMeter == "true") {
					t.Fatalf("console reads net samples = %v with netmeter=%q hostmetrics=%q", console.ReadsNetSamples(), netMeter, hostMetrics)
				}
			})
		}
	}
}

func TestNetMeter_ABrokenKubeletCAMeansTheCardKeepsReadingHostMonitoring(t *testing.T) {
	netMeterStarted.Store(false)
	t.Setenv("NETMETER_KUBELET_CA_FILE", filepath.Join(t.TempDir(), "missing.crt"))
	cfg := netMeterConfig(t, "", "true")
	if netMeterSampler(cfg, nullNetStore{}, nullCluster{}) != nil {
		t.Fatal("no CA: the meter does not start")
	}
	if postgres.NewAdminConsole(nil).WithNetSamples(netMeterRunning).ReadsNetSamples() {
		t.Fatal("the flag is on but nothing is being measured: the card must not switch to an empty table")
	}
}

type namespacedStore struct{ nullNetStore }

func (namespacedStore) FindAll() ([]*domain.DatabaseInstance, error) {
	return []*domain.DatabaseInstance{{ProjectID: "p1", Namespace: "ns-1"}, {ProjectID: "p2"}}, nil
}

type sharedNamespaceStore struct{ nullNetStore }

func (sharedNamespaceStore) FindAll() ([]*domain.DatabaseInstance, error) {
	return []*domain.DatabaseInstance{
		{ProjectID: "p1", Namespace: "ns-1"}, {ProjectID: "p1", Namespace: "ns-1"},
		{ProjectID: "p1", Namespace: "ns-shared"}, {ProjectID: "p2", Namespace: "ns-shared"},
	}, nil
}

func TestANamespaceClaimedByTwoProjectsIsLeftOutAndSaid(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	got, err := namespaceProjectsOf(sharedNamespaceStore{})(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got["ns-1"] != "p1" {
		t.Errorf("two instances of one project in a namespace still map to it: %v", got)
	}
	if _, present := got["ns-shared"]; present {
		t.Errorf("a namespace two projects claim must not be charged to either: %v", got)
	}
	if !strings.Contains(logged.String(), "ns-shared") {
		t.Errorf("the conflict is not said: %q", logged.String())
	}
}

func TestNamespacesMapToTheirProjectsAndUnnamedOnesAreLeftOut(t *testing.T) {
	projects := namespaceProjectsOf(namespacedStore{})
	if projects == nil {
		t.Fatal("a store that lists instances must give a directory")
	}
	got, err := projects(context.Background())
	if err != nil || len(got) != 1 || got["ns-1"] != "p1" {
		t.Errorf("%v %v", got, err)
	}
	if namespaceProjectsOf(nullNetStore{}) != nil {
		t.Error("a store with no project list gives no directory")
	}
}

type functionCluster struct{ nullCluster }

func (functionCluster) FunctionPods(context.Context) ([]netmeter.FunctionPod, error) { return nil, nil }

func TestFunctionRuntimesAreMeteredOnlyWhenTheClusterAndStoreCanSayWhereTheyAre(t *testing.T) {
	plain := nullCluster{}
	if withFunctionRuntimes(plain, plain, namespacedStore{}) != netmeter.ClusterReader(plain) {
		t.Error("a cluster that cannot list function pods is metered as before")
	}
	if withFunctionRuntimes(plain, functionCluster{}, nullNetStore{}) != netmeter.ClusterReader(plain) {
		t.Error("a store that cannot map namespaces is metered as before")
	}
	if withFunctionRuntimes(plain, functionCluster{}, namespacedStore{}) == netmeter.ClusterReader(plain) {
		t.Error("both present: function runtimes are added")
	}
}
