package docbrowser

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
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

// Gateway 0.117.0 says an unavailable database with codes of its own too: it cannot be reached (6), it is
// shutting down (91), or its pool has no connection (261, with the text that gives no reason).
func TestAnUnavailableDatabaseIsSaidInPlainWordsWhateverTheCode(t *testing.T) {
	for _, answer := range []struct {
		code       int32
		text, want string
	}{
		{6, "could not connect to the node", cannotReach},
		{91, "Request terminated due to shutdown on the server.", cannotReach},
		{91, "Graceful shutdown requested", cannotReach},
		{261, "An unexpected internal error has occurred.", cannotTell},
	} {
		reply := func(string, bson.Raw) bson.D {
			return bson.D{{Key: "ok", Value: 0.0}, {Key: "code", Value: answer.code}, {Key: "errmsg", Value: answer.text}}
		}
		for name, change := range changes(realService(t, gatewayThat(t, reply), false)) {
			err := change()
			got := PublicMessage(err)
			if !errors.Is(err, ErrUnavailable) || !strings.Contains(got, answer.want) || !strings.HasSuffix(got, unsure) ||
				strings.Contains(got, answer.text) {
				t.Errorf("%s, code %d: %q", name, answer.code, got)
			}
		}
	}
}

// pausedPool is what the driver answers while its connections are paused: a pool error, under a command error.
type pausedPool struct{}

func (pausedPool) Error() string   { return "connection pool was cleared" }
func (pausedPool) Retryable() bool { return true }

// After one failed connection the driver pauses its pool, and a change that finds it paused was never sent.
func TestAChangeThatFoundThePoolPausedChangedNothing(t *testing.T) {
	paused := mongo.CommandError{Message: "connection pool was cleared", Labels: []string{"TransientTransactionError"}, Wrapped: pausedPool{}}
	for name, change := range changes(newTestService(&fakeStore{err: paused})) {
		if got := PublicMessage(change()); !strings.Contains(got, cannotReach) || !strings.HasSuffix(got, unchanged) {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestChangesSideBySideWithAFailedLoginChangedNothing(t *testing.T) {
	lost := func(string, bson.Raw) bson.D { return nil }
	svc := realService(t, gatewayThat(t, lost), true)
	var all sync.WaitGroup
	for range 8 {
		for name, change := range changes(svc) {
			all.Go(func() {
				if got := PublicMessage(change()); !strings.HasSuffix(got, unchanged) {
					t.Errorf("%s: %q", name, got)
				}
			})
		}
	}
	all.Wait()
}
