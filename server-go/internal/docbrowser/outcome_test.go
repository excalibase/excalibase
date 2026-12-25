package docbrowser

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

const unsure = "The change may or may not have been applied. Reload and check before doing it again."

func changes(svc *Service) map[string]func() error {
	ctx := context.Background()
	ns := Namespace{Database: "shop", Collection: "orders"}
	return map[string]func() error{
		"insert":            func() error { _, err := svc.Insert(ctx, "p", ns, []byte(`{"a":1}`)); return err },
		"replace":           func() error { return svc.Replace(ctx, "p", ns, `"x"`, []byte(`{"a":1}`)) },
		"update":            func() error { return svc.Update(ctx, "p", ns, `"x"`, []byte(`{"$inc":{"a":1}}`)) },
		"delete":            func() error { return svc.Delete(ctx, "p", ns, `"x"`) },
		"create collection": func() error { return svc.CreateCollection(ctx, "p", ns) },
		"drop collection":   func() error { return svc.DropCollection(ctx, "p", ns) },
		"create index": func() error {
			_, err := svc.CreateIndex(ctx, "p", ns, []byte(`{"keys":{"a":1}}`))
			return err
		},
		"drop index": func() error { return svc.DropIndex(ctx, "p", ns, "a_1") },
	}
}

// EXC-1263: a change whose answer is lost is never reported as simply failed.
func TestALostAnswerToAChangeSaysItMayHaveBeenApplied(t *testing.T) {
	for cause, kind := range map[error]error{io.ErrUnexpectedEOF: ErrUnavailable, context.DeadlineExceeded: ErrTimeout} {
		for name, change := range changes(newTestService(&fakeStore{err: cause})) {
			err := change()
			if !strings.HasSuffix(PublicMessage(err), unsure) {
				t.Errorf("%s after %v: %q", name, cause, PublicMessage(err))
			}
			if !errors.Is(err, kind) {
				t.Errorf("%s after %v: the status must stay that of %v", name, cause, kind)
			}
		}
	}
}

func TestAChangeThatNeverLeftAndAReadKeepTheirMessages(t *testing.T) {
	unreached := topology.ServerSelectionError{Wrapped: context.DeadlineExceeded}
	for name, change := range changes(newTestService(&fakeStore{err: unreached})) {
		if got := PublicMessage(change()); strings.Contains(got, unsure) {
			t.Errorf("%s never reached the gateway, yet: %q", name, got)
		}
	}
	_, err := newTestService(&fakeStore{err: io.ErrUnexpectedEOF}).ListDatabases(context.Background(), "p")
	if PublicMessage(err) != ErrUnavailable.Error() {
		t.Errorf("a read: %q", PublicMessage(err))
	}
}

// The same with the real driver's own errors, not stand-ins.
func TestTheRealDriversLostAnswerIsNotARefusal(t *testing.T) {
	lost := gatewayThat(t, func(string, bson.Raw) bson.D { return nil })
	for name, change := range changes(realService(t, lost, false)) {
		err := change()
		if !strings.HasSuffix(PublicMessage(err), unsure) || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %q (%v)", name, PublicMessage(err), err)
		}
	}
}

func TestTheRealDriversRefusedDialIsNotUnsure(t *testing.T) {
	for name, change := range changes(realService(t, "127.0.0.1:1", false)) {
		if got := PublicMessage(change()); strings.Contains(got, unsure) || got == "" {
			t.Errorf("%s never left, yet: %q", name, got)
		}
	}
}

// Failures from before anything was sent, as the driver types them.
func TestAFailureBeforeSendingIsNeverUnsure(t *testing.T) {
	for _, unsent := range []error{
		&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		topology.WaitQueueTimeoutError{Wrapped: context.DeadlineExceeded},
		topology.ServerSelectionError{Wrapped: context.DeadlineExceeded},
	} {
		for name, change := range changes(newTestService(&fakeStore{err: unsent})) {
			if got := PublicMessage(change()); strings.Contains(got, unsure) {
				t.Errorf("%s after %T: %q", name, unsent, got)
			}
		}
	}
}
