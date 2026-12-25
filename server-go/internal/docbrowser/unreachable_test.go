package docbrowser

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/mongo/driver/topology"
)

const (
	cannotReach = "cannot be reached right now"
	// cannotTell is what is said of the gateway's internal error without a reason: it may be either.
	cannotTell = "may be unreachable right now"
	unchanged  = "Nothing was changed."
)

// internalErrorReply is what the gateway answers, word for word, while the
// database behind it is down.
func internalErrorReply(string, bson.Raw) bson.D {
	return bson.D{
		{Key: "ok", Value: 0.0},
		{Key: "code", Value: int32(1)},
		{Key: "codeName", Value: "InternalError"},
		{Key: "errmsg", Value: "[ActivityId=92e0bd84] An unexpected internal error has occurred."},
	}
}

// EXC-1263: the gateway's internal error is not a verdict on the query.
func TestAGatewayInternalErrorOnAChangeSaysTheDatabaseCannotBeReached(t *testing.T) {
	for name, change := range changes(realService(t, gatewayThat(t, internalErrorReply), false)) {
		err := change()
		message := PublicMessage(err)
		var refused *QueryError
		if errors.As(err, &refused) || !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: reported as a refusal of the request: %v", name, err)
		}
		if strings.Contains(message, "ActivityId") || !strings.Contains(message, cannotTell) || !strings.HasSuffix(message, unsure) {
			t.Errorf("%s: %q", name, message)
		}
	}
}

func TestAGatewayInternalErrorOnAReadSaysTheDatabaseCannotBeReached(t *testing.T) {
	svc := realService(t, gatewayThat(t, internalErrorReply), false)
	ns := Namespace{Database: "shop", Collection: "orders"}
	ctx := context.Background()
	reads := map[string]func() error{
		"databases":   func() error { _, err := svc.ListDatabases(ctx, "p"); return err },
		"collections": func() error { _, err := svc.ListCollections(ctx, "p", "shop"); return err },
		"find":        func() error { _, err := svc.Find(ctx, "p", ns, FindRequest{}); return err },
		"count":       func() error { _, err := svc.Count(ctx, "p", ns, ""); return err },
		"indexes":     func() error { _, err := svc.ListIndexes(ctx, "p", ns); return err },
		"sample":      func() error { _, err := svc.Sample(ctx, "p", ns); return err },
	}
	for name, read := range reads {
		message := PublicMessage(read())
		if strings.Contains(message, "ActivityId") || !strings.Contains(message, cannotTell) || strings.Contains(message, "change") {
			t.Errorf("%s: %q", name, message)
		}
	}
}

func TestAChangeThatNeverLeftSaysNothingWasChanged(t *testing.T) {
	unreached := topology.ServerSelectionError{Wrapped: context.DeadlineExceeded}
	for name, change := range changes(newTestService(&fakeStore{err: unreached})) {
		if got := PublicMessage(change()); !strings.HasSuffix(got, unchanged) || strings.Contains(got, unsure) {
			t.Errorf("%s: %q", name, got)
		}
	}
	svc := NewService(failingConnector{ErrGatewayNotReady}, Options{})
	for name, change := range changes(svc) {
		err := change()
		got := PublicMessage(err)
		if !errors.Is(err, ErrGatewayNotReady) || !strings.Contains(got, cannotReach) || !strings.HasSuffix(got, unchanged) {
			t.Errorf("%s with no gateway: %q", name, got)
		}
	}
}

func TestALostAnswerToAChangeSaysTheDatabaseCannotBeReached(t *testing.T) {
	for name, change := range changes(newTestService(&fakeStore{err: io.ErrUnexpectedEOF})) {
		if got := PublicMessage(change()); !strings.Contains(got, cannotReach) || !strings.HasSuffix(got, unsure) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

type failingConnector struct{ err error }

func (c failingConnector) Store(context.Context, string) (Store, error) { return nil, c.err }

// The gateway answers a program limit with the same code and the database's own reason.
func TestAGatewayInternalErrorThatGivesAReasonShowsIt(t *testing.T) {
	const reason = "row is too big: size 9000, maximum size 8160"
	reply := func(string, bson.Raw) bson.D {
		return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: int32(1)},
			{Key: "errmsg", Value: "[ActivityId=92e0bd84] " + reason}}
	}
	for name, change := range changes(realService(t, gatewayThat(t, reply), false)) {
		err := change()
		var refused *QueryError
		if !errors.As(err, &refused) || PublicMessage(err) != reason {
			t.Errorf("%s: %q (%v)", name, PublicMessage(err), err)
		}
	}
}

// A login that failed sent nothing, however it failed.
func TestAFailedLoginChangedNothing(t *testing.T) {
	refused := func(string, bson.Raw) bson.D {
		return bson.D{{Key: "ok", Value: 0.0}, {Key: "errmsg", Value: "Authentication failed"}, {Key: "code", Value: int32(18)}}
	}
	lost := func(string, bson.Raw) bson.D { return nil }
	for how, reply := range map[string]func(string, bson.Raw) bson.D{"refused": refused, "lost": lost} {
		for name, change := range changes(realService(t, gatewayThat(t, reply), true)) {
			got := PublicMessage(change())
			if !strings.HasSuffix(got, unchanged) || strings.Contains(got, "Authentication") {
				t.Errorf("%s, login %s: %q", name, how, got)
			}
		}
	}
}
