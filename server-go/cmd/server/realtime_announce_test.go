package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/nats-io/nats.go"
)

const (
	liveTables    = "/api/projects/" + matrixProjectA + "/realtime"
	liveOrders    = liveTables + "/tables/public/orders"
	liveViewerID  = "live-viewer"
	liveClickTime = 10 * time.Second
)

// publicationDB is a project database with one table, public.orders, that
// speaks just enough of the protocol to list it and to switch its live updates.
type publicationDB struct {
	refuse bool // the switch fails, as in a project without live updates

	mu      sync.Mutex
	live    bool // what is committed
	pending bool
	inTx    bool
}

func (p *publicationDB) isLive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.live
}

func (p *publicationDB) listen(t *testing.T) map[string]string {
	t.Helper()
	host, port := serveTCP(t, p.serve)
	return map[string]string{"host": host, "port": port, "username": "excalibase_app", "password": "unused", "database": "app"}
}

// serveTCP answers every connection with serve and returns the address.
func serveTCP(t *testing.T, serve func(net.Conn)) (host, port string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				serve(conn)
			}()
		}
	}()
	host, port, err = net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func pgMessage(kind byte, body string) string {
	size := binary.BigEndian.AppendUint32(nil, uint32(len(body)+4))
	return string(kind) + string(size) + body
}

func pgReadBody(r io.Reader) (string, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return "", err
	}
	body := make([]byte, binary.BigEndian.Uint32(size[:])-4)
	_, err := io.ReadFull(r, body)
	return string(body), err
}

func (p *publicationDB) serve(conn net.Conn) {
	r := bufio.NewReader(conn)
	if _, err := pgReadBody(r); err != nil { // the startup message
		return
	}
	_, _ = io.WriteString(conn, pgMessage('R', "\x00\x00\x00\x00")+pgMessage('Z', "I"))
	listing := false
	for {
		kind, err := r.ReadByte()
		if err != nil {
			return
		}
		body, err := pgReadBody(r)
		if err != nil || kind == 'X' {
			return
		}
		if kind == 'P' {
			listing = strings.Contains(body, "pg_class")
		}
		if _, err := io.WriteString(conn, p.answer(kind, body, listing)); err != nil {
			return
		}
	}
}

func (p *publicationDB) answer(kind byte, body string, listing bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	const textType = "\x00\x00\x00\x19"
	switch kind {
	case 'P':
		return pgMessage('1', "")
	case 'D':
		if !listing {
			return pgMessage('t', "\x00\x03"+strings.Repeat(textType, 3)) + pgMessage('n', "")
		}
		columns := "\x00\x03"
		for _, name := range []string{"schema", "table_name", "enabled"} {
			columns += name + "\x00" + strings.Repeat("\x00", 6) + textType + "\xff\xff" + "\xff\xff\xff\xff" + "\x00\x00"
		}
		return pgMessage('t', "\x00\x01"+textType) + pgMessage('T', columns)
	case 'B':
		p.pending = strings.Contains(body, "true")
		return pgMessage('2', "")
	case 'E':
		return p.execute(listing)
	case 'C':
		return pgMessage('3', "")
	case 'S':
		return p.ready()
	case 'Q':
		p.inTx = strings.HasPrefix(body, "BEGIN")
		if strings.HasPrefix(body, "COMMIT") {
			p.live = p.pending
		}
		tag, _, _ := strings.Cut(strings.TrimRight(body, "\x00"), " ")
		return pgMessage('C', tag+"\x00") + p.ready()
	}
	return ""
}

func (p *publicationDB) ready() string {
	if p.inTx {
		return pgMessage('Z', "T")
	}
	return pgMessage('Z', "I")
}

func (p *publicationDB) execute(listing bool) string {
	if listing {
		enabled := "f"
		if p.live {
			enabled = "t"
		}
		row := "\x00\x03"
		for _, value := range []string{"public", "orders", enabled} {
			row += "\x00\x00\x00" + string(rune(len(value))) + value
		}
		return pgMessage('D', row) + pgMessage('C', "SELECT 1\x00")
	}
	if p.refuse {
		return pgMessage('E', "SERROR\x00C42883\x00Mfunction does not exist\x00\x00")
	}
	if !p.inTx {
		p.live = p.pending
	}
	return pgMessage('C', "SELECT 1\x00")
}

// liveVault holds the login of project A's database and nothing else.
type liveVault struct {
	vaultclient.VaultClient
	creds map[string]string
}

func (v liveVault) Get(string) (map[string]string, error) { return v.creds, nil }

// liveBus records each event with what the database had committed by then.
type liveBus struct {
	db     *publicationDB
	events []domain.PolicyChangeEvent
	live   []bool
}

func (b *liveBus) PublishPolicyChange(_ context.Context, event domain.PolicyChangeEvent) {
	b.events, b.live = append(b.events, event), append(b.live, b.db.isLive())
}

// wantAnnounced checks the number of events, and that the last one came after
// the database had made the change.
func (b *liveBus) wantAnnounced(t *testing.T, events int, live bool) {
	t.Helper()
	if len(b.events) != events {
		t.Fatalf("%d events announced, want %d", len(b.events), events)
	}
	want := domain.PolicyChangeEvent{ProjectID: matrixProjectA, Kind: domain.SchemaChangeKind, Op: domain.OpChangeUpdate}
	if b.events[events-1] != want {
		t.Errorf("event: got %+v, want %+v", b.events[events-1], want)
	}
	if b.live[events-1] != live {
		t.Error("announced before the database had made the change")
	}
}

// liveRouter is the production router over project A as inst describes it, and
// the tokens of a developer, a viewer and somebody of another organization.
func liveRouter(t *testing.T, inst domain.DatabaseInstance, db *publicationDB, bus handler.PolicyChangePublisher) (http.Handler, callers) {
	t.Helper()
	t.Setenv("SCHEMA_DB_HOST", "")
	t.Setenv("SCHEMA_DB_PORT", "")
	t.Setenv("SCHEMA_DB_SSLMODE", "disable")
	inst.ProjectID, inst.OrgID = matrixProjectA, matrixOrgA
	instances := fakestore.NewInstances()
	if err := instances.Create(&inst); err != nil {
		t.Fatal(err)
	}
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	who := callers{}
	for id, place := range map[string]struct{ org, role string }{
		matrixDevID:   {matrixOrgA, domain.OrgRoleDeveloper},
		liveViewerID:  {matrixOrgA, domain.OrgRoleViewer},
		matrixOtherID: {matrixOrgB, domain.OrgRoleDeveloper},
	} {
		platform.AddMember(place.org, id, place.role)
		platform.Users[id] = &domain.User{ID: id, Role: "user", Active: true}
		who[id] = testutil.FixtureToken("live-" + id)
		hash := auth.HashToken(who[id])
		platform.ByHash[hash] = &domain.AccessToken{UserID: id, TokenHash: hash, Scopes: auth.ScopeSession}
	}
	deps := matrixDeps(t, instances)
	deps.orgHandler = handler.NewOrgHandler(platform, nil)
	deps.creditsHandler = matrixCreditsHandler(platform)
	deps.planBudgetHandler = matrixPlanBudgetHandler(platform)
	deps.retainedBackups = matrixRetainedBackups(platform)
	withPlatformContainers(deps, platform)
	deps.realtimeHandler = handler.NewRealtimeHandler(instances, platform.Orgs, liveVault{creds: db.listen(t)})
	deps.schemaHandler = &handler.SchemaHandler{}
	if bus != nil {
		deps.schemaHandler.SetPublisher(bus)
	}
	return buildRouter(config.AppConfig{DeploymentMode: "selfhosted"}, platform, instances, deps), who
}

func liveClick(router http.Handler, method, path, token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	answer := httptest.NewRecorder()
	router.ServeHTTP(answer, request)
	return answer
}

// EXC-1525: the engine caches which tables are live with the schema, so a
// switch it is not told of stays unseen until that cache runs out.
func TestALiveUpdatesSwitchIsAnnouncedOnceItIsMade(t *testing.T) {
	for _, switched := range []struct {
		name, method, path, answer string
		live                       bool
	}{
		{"one table on", http.MethodPut, liveOrders, `"enabled":true`, true},
		{"one table off", http.MethodDelete, liveOrders, `"enabled":false`, false},
		{"all on", http.MethodPost, liveTables + "/enable-all", `"added":1`, true},
		{"all off", http.MethodPost, liveTables + "/disable-all", `"dropped":1`, false},
	} {
		t.Run(switched.name, func(t *testing.T) {
			db := &publicationDB{live: !switched.live}
			bus := &liveBus{db: db}
			router, who := liveRouter(t, domain.DatabaseInstance{Status: "ACTIVE"}, db, bus)

			answer := liveClick(router, switched.method, switched.path, who[matrixDevID])
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), switched.answer) {
				t.Fatalf("got %d %s, want 200 with %s", answer.Code, answer.Body, switched.answer)
			}
			bus.wantAnnounced(t, 1, switched.live)
			// The second click changes nothing and is announced as a repeated schema change is.
			if again := liveClick(router, switched.method, switched.path, who[matrixDevID]); again.Code != http.StatusOK {
				t.Fatalf("second click: got %d %s, want 200", again.Code, again.Body)
			}
			bus.wantAnnounced(t, 2, switched.live)
		})
	}
}

func TestALiveUpdatesSwitchThatIsNotMadeIsNotAnnounced(t *testing.T) {
	active := domain.DatabaseInstance{Status: "ACTIVE"}
	for _, refused := range []struct {
		name, method, path, caller string
		inst                       domain.DatabaseInstance
		refuse                     bool
		status                     int
	}{
		{"reading the list", http.MethodGet, liveTables + "/tables", matrixDevID, active, false, http.StatusOK},
		{"a viewer", http.MethodDelete, liveOrders, liveViewerID, active, false, http.StatusForbidden},
		{"another organization", http.MethodDelete, liveOrders, matrixOtherID, active, false, http.StatusNotFound},
		{"not signed in", http.MethodDelete, liveOrders, "", active, false, http.StatusUnauthorized},
		{"a project without live updates", http.MethodDelete, liveOrders, matrixDevID, active, true, http.StatusBadRequest},
		{"a project without live updates, all", http.MethodPost, liveTables + "/disable-all", matrixDevID, active, true, http.StatusInternalServerError},
		{"MySQL", http.MethodDelete, liveOrders, matrixDevID, domain.DatabaseInstance{Status: "ACTIVE", DBType: domain.MySQL}, false, http.StatusConflict},
		{"no database", http.MethodDelete, liveOrders, matrixDevID, domain.DatabaseInstance{Status: "ACTIVE", NoDatabase: true}, false, http.StatusConflict},
	} {
		t.Run(refused.name, func(t *testing.T) {
			db := &publicationDB{live: true, refuse: refused.refuse}
			bus := &liveBus{db: db}
			router, who := liveRouter(t, refused.inst, db, bus)
			if answer := liveClick(router, refused.method, refused.path, who[refused.caller]); answer.Code != refused.status {
				t.Errorf("status: got %d %s, want %d", answer.Code, answer.Body, refused.status)
			}
			if len(bus.events) != 0 || !db.isLive() {
				t.Errorf("events %v, still live %t; want no event and no change", bus.events, db.isLive())
			}
		})
	}
}

// A paused project's database is away: the click fails as before, and says nothing.
func TestALiveUpdatesSwitchOfAPausedProjectIsNotAnnounced(t *testing.T) {
	db := &publicationDB{live: true}
	bus := &liveBus{db: db}
	router, who := liveRouter(t, domain.DatabaseInstance{Status: "PAUSED"}, db, bus)
	t.Setenv("SCHEMA_DB_HOST", "127.0.0.1")
	t.Setenv("SCHEMA_DB_PORT", "1")
	if answer := liveClick(router, http.MethodDelete, liveOrders, who[matrixDevID]); answer.Code < http.StatusBadRequest {
		t.Errorf("status: got %d, want a failure", answer.Code)
	}
	if len(bus.events) != 0 {
		t.Errorf("events: got %v, want none", bus.events)
	}
}

// clickWithin fails the test when the click waits for the bus.
func clickWithin(t *testing.T, router http.Handler, token string) {
	t.Helper()
	answered := make(chan int, 1)
	go func() { answered <- liveClick(router, http.MethodDelete, liveOrders, token).Code }()
	select {
	case code := <-answered:
		if code != http.StatusOK {
			t.Fatalf("status: got %d, want 200", code)
		}
	case <-time.After(liveClickTime):
		t.Fatal("the click waits for the bus")
	}
}

func TestALiveUpdatesSwitchWithTheBusAway(t *testing.T) {
	away, err := service.NewPolicyChangePublisher("nats://127.0.0.1:1", nats.RetryOnFailedConnect(true))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(away.Close)
	for name, bus := range map[string]handler.PolicyChangePublisher{"not reachable": away, "none set up": nil} {
		t.Run(name, func(t *testing.T) {
			db := &publicationDB{live: true}
			router, who := liveRouter(t, domain.DatabaseInstance{Status: "ACTIVE"}, db, bus)
			clickWithin(t, router, who[matrixDevID])
			if db.isLive() {
				t.Error("the table is still live")
			}
		})
	}
}

// The bus takes the connection and then reads nothing until the click has been
// answered; what was announced meanwhile reaches it once it reads again.
func TestALiveUpdatesSwitchWithABusThatHangsAndIsLate(t *testing.T) {
	wake, heard := make(chan struct{}), make(chan string, 1)
	host, port := serveTCP(t, func(conn net.Conn) {
		lines := bufio.NewScanner(conn)
		_, _ = io.WriteString(conn, "INFO {\"max_payload\":1048576}\r\n")
		for lines.Scan() {
			if lines.Text() == "PING" {
				break
			}
		}
		_, _ = io.WriteString(conn, "PONG\r\n")
		<-wake
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), "PUB ") {
				heard <- lines.Text()
				return
			}
		}
	})
	bus, err := service.NewPolicyChangePublisher("nats://"+net.JoinHostPort(host, port), nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	router, who := liveRouter(t, domain.DatabaseInstance{Status: "ACTIVE"}, &publicationDB{live: true}, bus)
	clickWithin(t, router, who[matrixDevID])
	close(wake)
	select {
	case line := <-heard:
		if !strings.HasPrefix(line, "PUB policies."+matrixProjectA+".changed ") {
			t.Errorf("heard %q", line)
		}
	case <-time.After(liveClickTime):
		t.Fatal("the announcement never reached the bus")
	}
}
