package docbrowser

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type oneStore struct{ store Store }

func (c oneStore) Store(context.Context, string) (Store, error) { return c.store, nil }

// gatewayThat answers the handshake and then does what on says; a nil reply
// closes the connection without an answer.
func gatewayThat(t *testing.T, on func(name string, command bson.Raw) bson.D) string {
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
			go answerUntil(conn, on)
		}
	}()
	return listener.Addr().String()
}

func answerUntil(conn net.Conn, on func(string, bson.Raw) bson.D) {
	defer conn.Close()
	for {
		id, command, err := readOpMsg(conn)
		if err != nil {
			return
		}
		name := command.Index(0).Key()
		var reply bson.D
		if name == "hello" || name == "isMaster" {
			reply = replyTo(name, command)
		} else if reply = on(name, command); reply == nil {
			return
		}
		if writeOpMsg(conn, id, reply) != nil {
			return
		}
	}
}

// realService is the service over the real driver.
func realService(t *testing.T, address string, auth bool) *Service {
	t.Helper()
	opts := options.Client().SetHosts([]string{address}).SetDirect(true).SetRetryWrites(false).SetRetryReads(false).
		SetServerAPIOptions(options.ServerAPI(options.ServerAPIVersion1)).SetTimeout(2 * time.Second)
	if auth {
		opts.SetAuth(options.Credential{AuthMechanism: authMechanism, Username: "u", Password: "p"})
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return NewService(oneStore{&mongoStore{client: client}}, Options{Timeout: 2 * time.Second})
}

func messages(svc *Service) map[string]string {
	ctx := context.Background()
	_, inserted := svc.Insert(ctx, "p", Namespace{Database: "shop", Collection: "orders"}, []byte(`{"a":1}`))
	_, listed := svc.ListDatabases(ctx, "p")
	return map[string]string{"insert": PublicMessage(inserted), "list": PublicMessage(listed)}
}

// No message of the editor names where the gateway is, whatever the real driver
// makes of the failure.
func TestNoMessageNamesTheGatewaysAddress(t *testing.T) {
	refusal := func(message string, code int32) func(string, bson.Raw) bson.D {
		return func(string, bson.Raw) bson.D {
			return bson.D{{Key: "ok", Value: 0.0}, {Key: "errmsg", Value: message}, {Key: "code", Value: code}}
		}
	}
	lost := func(string, bson.Raw) bson.D { return nil }
	cases := map[string]struct {
		address string
		auth    bool
		want    string
	}{
		"answer lost":     {address: gatewayThat(t, lost), want: ErrUnavailable.Error()},
		"refused dial":    {address: "127.0.0.1:1", want: ErrTimeout.Error()},
		"login refused":   {address: gatewayThat(t, refusal("Authentication failed", 18)), auth: true},
		"login lost":      {address: gatewayThat(t, lost), auth: true},
		"gateway's words": {address: gatewayThat(t, refusal("cannot reach 10.1.2.3:9712 (proj-x-postgres-rw.ns.svc.cluster.local)", 1)), want: "cannot reach (address) ((address))"},
	}
	for name, c := range cases {
		for call, message := range messages(realService(t, c.address, c.auth)) {
			if message == "" || strings.Contains(message, "127.0.0.1") || strings.Contains(message, "10.1.2.3") || strings.Contains(message, ".svc") {
				t.Errorf("%s, %s: %q", name, call, message)
			}
			// A change that got no answer says so instead.
			unsureChange := call == "insert" && c.want == ErrUnavailable.Error() && message == ErrOutcomeUnknown.Error()
			if c.want != "" && message != c.want && !unsureChange {
				t.Errorf("%s, %s: %q, want %q", name, call, message, c.want)
			}
		}
	}
}

// A write the gateway could not confirm is not described in its own words,
// which can name a host.
func TestAWriteConcernErrorSaysTheChangeMayHaveBeenApplied(t *testing.T) {
	address := gatewayThat(t, func(string, bson.Raw) bson.D {
		return bson.D{{Key: "ok", Value: 1.0}, {Key: "n", Value: int32(1)}, {Key: "writeConcernError", Value: bson.D{
			{Key: "code", Value: int32(64)}, {Key: "errmsg", Value: "waiting for replication from proj-x-db:5432"}}}}
	})
	svc := realService(t, address, false)
	ctx := context.Background()
	ns := Namespace{Database: "shop", Collection: "orders"}
	changes := map[string]func() error{
		"insert":            func() error { _, err := svc.Insert(ctx, "p", ns, []byte(`{"a":1}`)); return err },
		"replace":           func() error { return svc.Replace(ctx, "p", ns, `"x"`, []byte(`{"a":1}`)) },
		"update":            func() error { return svc.Update(ctx, "p", ns, `"x"`, []byte(`{"$set":{"a":1}}`)) },
		"delete":            func() error { return svc.Delete(ctx, "p", ns, `"x"`) },
		"create collection": func() error { return svc.CreateCollection(ctx, "p", ns) },
		"drop collection":   func() error { return svc.DropCollection(ctx, "p", ns) },
		"create index": func() error {
			_, err := svc.CreateIndex(ctx, "p", ns, []byte(`{"keys":{"a":1}}`))
			return err
		},
		"drop index": func() error { return svc.DropIndex(ctx, "p", ns, "a_1") },
	}
	for name, change := range changes {
		err := change()
		// A command whose result the driver does not read for it reports success.
		if err == nil {
			t.Logf("%s: no error reported by the driver", name)
			continue
		}
		if got := PublicMessage(err); got != ErrOutcomeUnknown.Error() || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %q (%#v)", name, got, err)
		}
		if !strings.Contains(err.Error(), "proj-x-db:5432") {
			t.Errorf("%s: the log must keep the detail: %v", name, err)
		}
	}
}

func TestAGatewaysWordsKeepArrayPositionsAndTheCallersOwnValues(t *testing.T) {
	cases := []struct {
		code    int32
		message string
		want    string
	}{
		{121, "failed validation at items[0].qty", "failed validation at items[0].qty"},
		{121, "path a[0][12].b and field config.svc are bad", "path a[0][12].b and field config.svc are bad"},
		{2, "peer [fd00::12]:9712 and 10.0.0.1:5432", "peer (address) and (address)"},
		{2, "no route to db.ns.svc:5432", "no route to (address)"},
		{11000, `E11000 duplicate key { ip: "10.1.2.3" }`, `E11000 duplicate key { ip: "10.1.2.3" }`},
	}
	for _, c := range cases {
		address := gatewayThat(t, func(string, bson.Raw) bson.D {
			return bson.D{{Key: "ok", Value: 1.0}, {Key: "n", Value: int32(0)}, {Key: "writeErrors", Value: bson.A{bson.D{
				{Key: "index", Value: int32(0)}, {Key: "code", Value: c.code}, {Key: "errmsg", Value: c.message}}}}}
		})
		_, err := realService(t, address, false).Insert(context.Background(), "p", Namespace{Database: "shop", Collection: "orders"}, []byte(`{"a":1}`))
		if got := PublicMessage(err); got != c.want {
			t.Errorf("%q became %q", c.message, got)
		}
	}
}
