package dockerapps

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// Apps search apps.internal, and musl stops at the failed lookup there on a network with no way out: a database
// answers to <its container>.apps.internal too, so its own name resolves (EXC-1224).
func databaseAlias(container string) []string {
	return []string{container + "." + engineproxy.AppServiceDomain}
}

// The harness's databases are known to the runtime by id, as an install records them; DATABASE_URL names them.
const (
	testDBName    = "excalibase-proj-abc-postgres"
	siblingDBName = "excalibase-proj-def-postgres"
)

func (h *harness) aliasesOf(container, network string) []string {
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	found, err := h.engine.find(container)
	if err != nil {
		return nil
	}
	return slices.Clone(found.aliases[network])
}

func TestEveryDatabaseOnAProjectNetworkAnswersToItsNameUnderTheServiceDomain(t *testing.T) {
	h, _ := siblingHarness(t)
	h.deploy(freeApp(), "dep-1")

	for database, name := range map[string]string{testDB: testDBName, siblingDB: siblingDBName} {
		if got := h.aliasesOf(database, testNet); !slices.Equal(got, databaseAlias(name)) {
			t.Errorf("%s answers to %v, want %v", database, got, databaseAlias(name))
		}
	}
}

// onWithoutName puts the database on the project network as an install from before the name has it.
func (h *harness) onWithoutName(database string) {
	h.t.Helper()
	ctx := context.Background()
	if err := h.engine.NetworkDisconnect(ctx, testNet, database, true); err != nil {
		h.t.Fatal(err)
	}
	if err := h.engine.NetworkConnect(ctx, testNet, database, nil); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) engineCalls() []string {
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	return slices.Clone(h.engine.calls)
}

// Moving a running database cuts it off its apps, for up to a minute on a busy engine: it is never moved. It gets
// the name when the platform next starts it (the provisioner), and the log says how many wait for that.
func TestADatabaseAlreadyOnItsNetworkIsNeverMoved(t *testing.T) {
	for engine, podman := range map[string]bool{"docker": false, "podman": true} {
		h := newHarness(t, nil)
		h.rollout(freeApp(), "dep-1")
		h.onWithoutName(testDB)
		h.rt.opts.Isolate = podman
		before := len(h.engineCalls())

		if err := h.rt.Reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}

		if after := h.engineCalls()[before:]; slices.Contains(after, "disconnect "+testNet+" "+testDBName) {
			t.Errorf("%s: a running database was moved: %v", engine, after)
		}
		if got := h.aliasesOf(testDB, testNet); len(got) != 0 {
			t.Errorf("%s: the database answers to %v without having been moved", engine, got)
		}
	}
}

// The owner of the install reads in the log how many databases an app on Alpine cannot find yet. With a way out,
// and on Podman, the name resolves without the alias, so nothing is said.
func TestTheStartSaysHowManyDatabasesLackTheName(t *testing.T) {
	for label, c := range map[string]struct {
		egress, podman bool
		said           bool
	}{"docker, no egress": {said: true}, "docker, egress": {egress: true}, "podman": {podman: true}} {
		h := newHarness(t, nil)
		h.rollout(freeApp(), "dep-1")
		h.onWithoutName(testDB)
		h.rt.opts.Egress, h.rt.opts.Isolate = c.egress, c.podman
		var out bytes.Buffer
		log.SetOutput(&out)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		h.rt.KeepReconciled(ctx, time.Hour, func(error) {})
		log.SetOutput(os.Stderr)

		if said := strings.Contains(out.String(), "1 database(s) do not have the name"); said != c.said {
			t.Errorf("%s: said=%v, want %v; log: %s", label, said, c.said, out.String())
		}
	}
}

// A new database, and the new container an upgrade, an in-place restore or a recreate leaves, is not on the
// project network yet: it joins under the name, which moves nothing.
func TestADatabaseContainerNotYetOnTheNetworkJoinsUnderTheName(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	if err := h.engine.NetworkDisconnect(context.Background(), testNet, testDB, true); err != nil {
		t.Fatal(err)
	}

	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := h.aliasesOf(testDB, testNet); !slices.Equal(got, databaseAlias(testDBName)) {
		t.Fatalf("the replaced database answers to %v", got)
	}
}

func TestThePreviewsDatabaseNetworkNamesTheDatabaseToo(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")

	if got := h.aliasesOf(testDB, previewDatabaseNet); !slices.Equal(got, databaseAlias(testDBName)) {
		t.Fatalf("the previews reach a database that answers to %v", got)
	}
}

// refusesAliases refuses every connect that names an alias, as an engine proxy of an older release does.
type refusesAliases struct{ Engine }

func (r refusesAliases) NetworkConnect(ctx context.Context, name, ref string, settings *network.EndpointSettings) error {
	if settings != nil && len(settings.Aliases) > 0 {
		return errors.New("refused by the engine proxy")
	}
	return r.Engine.NetworkConnect(ctx, name, ref, settings)
}

// A name that cannot be given must not cost the apps their database: it joins without it, and the pass says why.
func TestADatabaseRefusedItsNameStaysOnTheNetwork(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(freeApp(), "dep-1")
	if err := h.engine.NetworkDisconnect(context.Background(), testNet, testDB, true); err != nil {
		t.Fatal(err)
	}
	h.rt.engine = refusesAliases{h.rt.engine}

	if err := h.rt.Reconcile(context.Background()); err == nil {
		t.Error("a refused name went unsaid")
	}
	h.engine.mu.Lock()
	defer h.engine.mu.Unlock()
	if !slices.Contains(h.engine.networks[testNet].members, testDB) {
		t.Fatal("the database was left off its project's network")
	}
}

// Names under the platform's prefix are the platform's containers, the databases among them.
func TestAnAppCannotTakeADatabasesName(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.serviceAlias("excalibase-shop-postgres"); err == nil {
		t.Error("an app named like a database would answer for it")
	}
}
