package mcpserver

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// The same table is read by Studio's test (connectionStringSame), so a coding tool and Studio give one string.
func TestTheConnectionStringAsksForTheSameTLSAsStudio(t *testing.T) {
	raw, err := os.ReadFile("testdata/sslmode_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		SingleHost bool   `json:"singleHost"`
		RequireTLS bool   `json:"requireTls"`
		SSLMode    string `json:"sslmode"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) != 3 {
		t.Fatal(len(cases), err)
	}
	for _, tc := range cases {
		// What the API sends: its two strings, spelled as the service spells them.
		endpoint := domain.DBEndpoint{RequireTLS: tc.RequireTLS}
		view := endpointView{RequireTLS: tc.RequireTLS, SingleHost: tc.SingleHost, PublicEnabled: true, Available: true, Port: 5432, ProjectID: "p-1"}
		api := domain.DBEndpointConnectionStrings("db.example.test", 5432, "app", "app")
		view.ConnectionStrings = &endpointStringsView{RequireTLS: api.RequireTLS, AllowPlaintext: api.AllowPlaintext}
		if tc.SingleHost {
			view.ConnectionStrings = &endpointStringsView{AllowPlaintext: domain.DBConnectionString("db.example.test", 5432, "app", "app", domain.SSLModeDisable)}
		}
		got := view.oneString()
		want := strings.Replace(domain.DBConnectionString("db.example.test", 5432, "app", "app", tc.SSLMode), "@", ":<password>@", 1)
		if tc.SSLMode == domain.SSLModeVerifyFull {
			want += "&sslrootcert=p-1-ca.crt"
		}
		if got.ConnectionString != want || got.ConnectionStrings != nil {
			t.Errorf("%+v (%s): %q %v, want %q", tc, endpoint.SSLMode(), got.ConnectionString, got.ConnectionStrings, want)
		}
	}
	if got := readAddressString("postgresql://ro@r.example.test:6432/app?sslmode=prefer"); got != "postgresql://ro:<password>@r.example.test:6432/app?sslmode=require" {
		t.Errorf("read address: %q", got)
	}
}

// MySQL fills only the TLS string, on a single host too: a tool must not answer with nothing.
func TestAMySQLEndpointStillHasItsString(t *testing.T) {
	for name, singleHost := range map[string]bool{"cluster": false, "single host": true} {
		view := endpointView{ProjectID: "p-1", SingleHost: singleHost, PublicEnabled: true, Available: true, Port: 3306,
			ConnectionStrings: &endpointStringsView{RequireTLS: "mysql://app@db.example.test:3306/app?ssl-mode=VERIFY_IDENTITY"}}
		if got := view.oneString().ConnectionString; got != "mysql://app:<password>@db.example.test:3306/app?ssl-mode=VERIFY_IDENTITY&ssl-ca=p-1-ca.crt" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Studio shows a string only for a public port that is open and answering; so does a tool.
func TestNoStringWithoutAPublicPortThatAnswers(t *testing.T) {
	both := func() *endpointStringsView {
		return &endpointStringsView{RequireTLS: "postgresql://a@h:1/d?sslmode=verify-full", MongoRequireTLS: "mongodb://a@h:2/?tls=true"}
	}
	for name, view := range map[string]endpointView{
		"public off":    {Available: true, Port: 1},
		"not answering": {PublicEnabled: true, Port: 1},
		"no port":       {PublicEnabled: true, Available: true},
	} {
		view.RequireTLS, view.ConnectionStrings = true, both()
		if got := view.oneString(); got.ConnectionString != "" || got.MongoString != "" || got.ConnectionStrings != nil {
			t.Errorf("%s: %q %q", name, got.ConnectionString, got.MongoString)
		}
	}
}

// The read address tool answers with the rewritten string, not the API's.
func TestTheReadAddressToolAsksForTLS(t *testing.T) {
	out := runRouteCase(t, routeCase{
		name: "read address", tool: "get_db_read_address", args: map[string]any{"project_id": testProjectA},
		features: []features.Feature{},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, projectsA+"/db-read-address/", 200, `{"projectId":"proj-a","connectionString":"postgresql://ro@r.example.test:6432/app?sslmode=prefer"}`)
		},
		expect: []string{"GET " + projectsA + "/db-read-address/"},
		check:  func(*testing.T, []recordedCall, map[string]any) {},
	})
	if !strings.Contains(out, "sslmode=require") || strings.Contains(out, "sslmode=prefer") {
		t.Errorf("out = %s", out)
	}
}

// The Mongo string waits for the gateway, as Studio's does, and carries the placeholder.
func TestTheMongoStringWaitsForTheGateway(t *testing.T) {
	yes, no := true, false
	for name, tc := range map[string]struct {
		available *bool
		port      int
		want      string
	}{
		"serving":     {&yes, 27017, "mongodb://app:<password>@db.example.test:27017/?tls=true"},
		"not yet":     {&no, 27017, ""},
		"not told":    {nil, 27017, ""},
		"no own port": {&yes, 0, ""},
	} {
		view := endpointView{PublicEnabled: true, Available: true, Port: 5432, MongoAvailable: tc.available, MongoPort: tc.port,
			ConnectionStrings: &endpointStringsView{MongoRequireTLS: "mongodb://app@db.example.test:27017/?tls=true"}}
		if got := view.oneString().MongoString; got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// A verifying string names the certificate file the description says to save.
func TestAVerifyingReadAddressNamesTheCertificate(t *testing.T) {
	got := readAddressView{ProjectID: "p-1", ConnectionString: "postgresql://ro@r.example.test:6432/app?sslmode=verify-full"}.asShown()
	if got.ConnectionString != "postgresql://ro:<password>@r.example.test:6432/app?sslmode=verify-full&sslrootcert=p-1-ca.crt" {
		t.Errorf("%q", got.ConnectionString)
	}
}

// EXC-1387: the gateway's certificate is private, so a Mongo string that names no file is refused.
func TestTheMongoStringNamesTheCertificate(t *testing.T) {
	yes := true
	for name, tc := range map[string]struct{ ca, want string }{
		"offered": {"PEM", "mongodb://app:<password>@db.example.test:27017/?tls=true&tlsCAFile=p-1-ca.crt"},
		"none":    {"", "mongodb://app:<password>@db.example.test:27017/?tls=true"},
	} {
		view := endpointView{ProjectID: "p-1", PublicEnabled: true, Available: true, Port: 5432, MongoAvailable: &yes, MongoPort: 27017,
			CACertificate:     tc.ca,
			ConnectionStrings: &endpointStringsView{MongoRequireTLS: "mongodb://app@db.example.test:27017/?tls=true"}}
		if got := view.oneString().MongoString; got != tc.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}
