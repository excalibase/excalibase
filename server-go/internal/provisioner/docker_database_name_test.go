package provisioner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

const (
	namedDB      = "excalibase-p1-postgres"
	namedDBAlias = namedDB + ".apps.internal"
	projectNet   = "excalibase-net-p1"
	cdcNet       = "excalibase-cdc"
	watcherName  = "excalibase-p1-watcher"
)

// namingEngine is an engine with one database: its state, the networks it is on with their aliases, and the
// calls that changed something, in order.
type namingEngine struct {
	mu          sync.Mutex
	running     bool
	networks    map[string][]string
	calls       []string
	refuseAlias bool
	// lostAnswer carries a disconnect out and fails its answer.
	lostAnswer bool
	// name is the one container's, namedDB when empty.
	name string
}

func (e *namingEngine) container() string {
	if e.name == "" {
		return namedDB
	}
	return e.name
}

func (e *namingEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks/"+projectNet):
		_ = json.NewEncoder(w).Encode(map[string]any{"Name": projectNet,
			"Labels": map[string]string{engineproxy.ManagedLabel: "true", "excalibase.project": "p1"}})
	case strings.HasSuffix(r.URL.Path, "/"+e.container()+"/json"):
		attached := map[string]any{}
		for name, aliases := range e.networks {
			attached[name] = map[string]any{"Aliases": aliases}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": e.container(), "Name": "/" + e.container(),
			"State":           map[string]any{"Status": "exited", "Running": e.running},
			"Config":          map[string]any{"Labels": map[string]string{engineproxy.ManagedLabel: "true"}},
			"HostConfig":      map[string]any{"NetworkMode": "excalibase-tenants"},
			"NetworkSettings": map[string]any{"Networks": attached}})
	case strings.HasSuffix(r.URL.Path, "/disconnect"):
		name := networkOf(r.URL.Path)
		delete(e.networks, name)
		e.calls = append(e.calls, "disconnect "+name)
		if e.lostAnswer {
			http.Error(w, `{"message":"no answer"}`, http.StatusInternalServerError)
		}
	case strings.HasSuffix(r.URL.Path, "/connect"):
		body, _ := io.ReadAll(r.Body)
		var sent struct{ EndpointConfig struct{ Aliases []string } }
		_ = json.Unmarshal(body, &sent)
		aliases := sent.EndpointConfig.Aliases
		if e.refuseAlias && len(aliases) > 0 {
			http.Error(w, `{"message":"refused"}`, http.StatusForbidden)
			return
		}
		e.networks[networkOf(r.URL.Path)] = aliases
		e.calls = append(e.calls, strings.TrimSpace("connect "+networkOf(r.URL.Path)+" "+strings.Join(aliases, ",")))
	case strings.HasSuffix(r.URL.Path, "/start"):
		e.running = true
		e.calls = append(e.calls, "start")
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Api-Version", "1.47")
		w.WriteHeader(http.StatusOK)
	}
}

func networkOf(path string) string {
	parts := strings.Split(path, "/")
	return parts[len(parts)-2]
}

// startThroughProxy is StartContainer by the real client through the real proxy.
func startThroughProxy(t *testing.T, engine *namingEngine) {
	t.Helper()
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	policy := engineproxy.Policy{ManagedLabel: engineproxy.ManagedLabel, Networks: []string{"excalibase-tenants"},
		NetworkPrefix: "excalibase-net-", ContainerPrefix: "excalibase-"}
	proxy := httptest.NewServer(engineproxy.NewHandler(policy, target, http.DefaultTransport))
	t.Cleanup(proxy.Close)
	client, err := NewRealDockerClient(DockerClientOptions{Host: "tcp://" + strings.TrimPrefix(proxy.URL, "http://"), Network: "excalibase-tenants"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.StartContainer(context.Background(), engine.container()); err != nil {
		t.Fatalf("start: %v", err)
	}
}

// A resume, a restart, a recreate without NET_RAW and a rolled-back upgrade all start a database that is already on
// its project network without the name: it gets it while stopped, when nothing is connected to it (EXC-1224).
func TestAStoppedDatabaseGetsItsNameBeforeItStarts(t *testing.T) {
	engine := &namingEngine{networks: map[string][]string{"excalibase-tenants": nil, projectNet: nil}}
	startThroughProxy(t, engine)
	want := []string{"disconnect " + projectNet, "connect " + projectNet + " " + namedDBAlias, "start"}
	if !slices.Equal(engine.calls, want) {
		t.Fatalf("calls %q, want %q", engine.calls, want)
	}
}

func TestAStartMovesNothingElse(t *testing.T) {
	for label, engine := range map[string]*namingEngine{
		"a running database":        {running: true, networks: map[string][]string{projectNet: nil}},
		"one that has its name":     {networks: map[string][]string{projectNet: {namedDBAlias}}},
		"a new one, on no project":  {networks: map[string][]string{"excalibase-tenants": nil}},
		"the engine's own networks": {networks: map[string][]string{"bridge": nil}},
	} {
		startThroughProxy(t, engine)
		if !slices.Equal(engine.calls, []string{"start"}) {
			t.Errorf("%s: calls %q", label, engine.calls)
		}
	}
}

// The name is not worth the database: refused, it goes back on as it was and still starts.
func TestADatabaseRefusedItsNameStartsOnItsNetwork(t *testing.T) {
	engine := &namingEngine{networks: map[string][]string{projectNet: nil}, refuseAlias: true}
	startThroughProxy(t, engine)
	want := []string{"disconnect " + projectNet, "connect " + projectNet, "start"}
	if !slices.Equal(engine.calls, want) {
		t.Fatalf("calls %q, want %q", engine.calls, want)
	}
}

// A disconnect that was carried out and whose answer was lost leaves the database off: it is put back.
func TestADisconnectWithALostAnswerStillPutsTheDatabaseBack(t *testing.T) {
	engine := &namingEngine{networks: map[string][]string{projectNet: nil}, lostAnswer: true}
	startThroughProxy(t, engine)
	want := []string{"disconnect " + projectNet, "connect " + projectNet + " " + namedDBAlias, "start"}
	if !slices.Equal(engine.calls, want) {
		t.Fatalf("calls %q, want %q", engine.calls, want)
	}
}

// Every start goes this way, a change watcher's and the platform's own networks' too: only a database, and only
// on a project's network, is named, and nothing else is even tried or warned about.
func TestOnlyADatabaseOnAProjectNetworkIsNamed(t *testing.T) {
	for label, engine := range map[string]*namingEngine{
		"a change watcher":                {name: watcherName, networks: map[string][]string{cdcNet: nil}},
		"a watcher on a project network":  {name: watcherName, networks: map[string][]string{projectNet: nil}},
		"a database on the watchers' bus": {networks: map[string][]string{cdcNet: nil}},
	} {
		var out bytes.Buffer
		log.SetOutput(&out)
		startThroughProxy(t, engine)
		log.SetOutput(os.Stderr)
		if !slices.Equal(engine.calls, []string{"start"}) || strings.Contains(out.String(), "keeps no name") {
			t.Errorf("%s: calls %q, log %q", label, engine.calls, out.String())
		}
	}
}
