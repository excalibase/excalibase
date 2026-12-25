//go:build integration

package docbrowser

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// lossyProxy ends TLS in the middle, and drops the gateway's answer to a command
// that carries marker, after the gateway has finished it.
type lossyProxy struct {
	mu     sync.Mutex
	marker []byte
	budget int
	sent   int
}

func (l *lossyProxy) arm(marker string, budget int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.marker, l.budget, l.sent = []byte(marker), budget, 0
}

func readMsg(r io.Reader) ([]byte, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	msg := make([]byte, binary.LittleEndian.Uint32(head))
	copy(msg, head)
	_, err := io.ReadFull(r, msg[4:])
	return msg, err
}

func (l *lossyProxy) start(t *testing.T, target string) string {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go l.relay(c, target)
		}
	}()
	return ln.Addr().String()
}

func (l *lossyProxy) relay(c net.Conn, target string) {
	defer c.Close()
	s, err := tls.Dial("tcp", target, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // test container
	if err != nil {
		return
	}
	defer s.Close()
	for {
		req, err := readMsg(c)
		if err != nil {
			return
		}
		drop := l.loses(req)
		if _, err := s.Write(req); err != nil {
			return
		}
		res, err := readMsg(s)
		if err != nil || drop {
			return
		}
		if _, err := c.Write(res); err != nil {
			return
		}
	}
}

// loses counts a marked command and says whether its answer is to be dropped.
func (l *lossyProxy) loses(req []byte) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.marker) == 0 || !bytes.Contains(req, l.marker) {
		return false
	}
	l.sent++
	return l.sent <= l.budget
}

// EXC-1263: an update whose answer is lost is sent once, with the options the
// connector dials with, so $inc is applied once.
func TestALostAnswerDoesNotRepeatAWriteOnARealGateway(t *testing.T) {
	ctx := context.Background()
	container := startGateway(ctx, t)
	direct := appRoleClient(ctx, t, container)
	host, err := container.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := container.MappedPort(ctx, gatewayPort)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &lossyProxy{}
	address := proxy.start(t, fmt.Sprintf("%s:%s", host, port.Port()))

	opts, err := newConnectorFixture(t).connector(t).clientOptions(ctx, gatewayTarget{
		inst: newConnectorFixture(t).projects.inst, address: "replaced", username: "excalibase_docbrowser", password: appPassword})
	if err != nil {
		t.Fatal(err)
	}
	// The proxy has a throwaway certificate; heartbeats stay out of the way.
	opts.SetHosts([]string{address}).
		SetTLSConfig(&tls.Config{InsecureSkipVerify: true}). //nolint:gosec // test proxy
		SetHeartbeatInterval(time.Hour)
	client, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

	coll := direct.Database("shop").Collection("lost")
	if _, err := coll.InsertOne(ctx, bson.D{{Key: "_id", Value: "seed"}, {Key: "n", Value: 0}}); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		t.Fatal(err)
	}
	proxy.arm("marker-inc", 1)
	_, err = (&mongoStore{client: client}).UpdateOne(ctx, Namespace{Database: "shop", Collection: "lost"}, "seed",
		bson.D{{Key: "$inc", Value: bson.D{{Key: "n", Value: 1}}}, {Key: "$set", Value: bson.D{{Key: "m", Value: "marker-inc"}}}})
	if err == nil {
		t.Error("a lost answer must be reported, not hidden by a second send")
	}
	var doc struct{ N int }
	if err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: "seed"}}).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.N != 1 || proxy.sent != 1 {
		t.Errorf("n=%d after %d sends, want 1 after 1", doc.N, proxy.sent)
	}
}
