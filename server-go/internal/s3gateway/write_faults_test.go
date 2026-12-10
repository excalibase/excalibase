package s3gateway_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// faultyControl fails the control-plane calls a test names; the rest go through.
type faultyControl struct {
	s3gateway.Control
	beginErr, finishErr, deleteManyErr error
	failDiscardOnly                    bool
	linkOverride                       string
	finishes                           atomic.Int32
	discards                           atomic.Int32
}

func (f *faultyControl) BeginPut(ctx context.Context, request wire.PutRequest) (*wire.PutResponse, error) {
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	ticket, err := f.Control.BeginPut(ctx, request)
	if err == nil && f.linkOverride != "" {
		ticket.URL = f.linkOverride
	}
	return ticket, err
}

func (f *faultyControl) FinishPut(ctx context.Context, request wire.PutDoneRequest) (*wire.PutDoneResponse, error) {
	f.finishes.Add(1)
	if request.Discard {
		f.discards.Add(1)
	}
	if f.finishErr != nil && (!f.failDiscardOnly || request.Discard) {
		return nil, f.finishErr
	}
	return f.Control.FinishPut(ctx, request)
}

func (f *faultyControl) DeleteMany(ctx context.Context, request wire.DeleteManyRequest) (*wire.DeleteManyResponse, error) {
	if f.deleteManyErr != nil {
		return nil, f.deleteManyErr
	}
	return f.Control.DeleteMany(ctx, request)
}

func withFaults(f *faultyControl) rigOption {
	return func(cfg *s3gateway.Config) {
		f.Control = cfg.Control
		cfg.Control = f
	}
}

type brokenStore struct{ err error }

func (b brokenStore) RoundTrip(*http.Request) (*http.Response, error) { return nil, b.err }

func withStoreTransport(rt http.RoundTripper) rigOption {
	return func(cfg *s3gateway.Config) { cfg.Store = &http.Client{Transport: rt} }
}

func TestAPutWhoseTicketCannotBeMintedStagesAndStoresNothing(t *testing.T) {
	faults := &faultyControl{beginErr: errors.New("control plane down")}
	g := newRig(t, withFaults(faults))
	g.seed()
	status, raw := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data"))
	if status != http.StatusServiceUnavailable || strings.Contains(raw, "control plane down") {
		t.Fatalf("%d %s", status, raw)
	}
	if g.world.stagedCount() != 0 || stored(t, g, "proj-1", "photos", "new.txt") != nil || faults.finishes.Load() != 0 {
		t.Fatal("a refused ticket left bytes behind or was confirmed")
	}
}

func TestAPutThatCannotBeConfirmedIsNotAcknowledged(t *testing.T) {
	faults := &faultyControl{finishErr: errors.New("control plane down")}
	g := newRig(t, withFaults(faults))
	g.seed()
	status, raw := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data"))
	if status != http.StatusServiceUnavailable || strings.Contains(raw, "ETag") {
		t.Fatalf("%d %s", status, raw)
	}
	if stored(t, g, "proj-1", "photos", "new.txt") != nil {
		t.Fatal("an unconfirmed put was recorded")
	}
}

func TestAStoreThatRefusesTheBytesDiscardsTheStagingAndTheClientSeesNoStoreDetail(t *testing.T) {
	for name, option := range map[string]rigOption{
		"a store that is unreachable": withStoreTransport(brokenStore{err: errors.New("dial tcp 10.1.2.3:9000: refused")}),
		"a store that answers 500": withStoreTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody, Header: http.Header{}}, nil
		})),
	} {
		t.Run(name, func(t *testing.T) {
			faults := &faultyControl{}
			g := newRig(t, withFaults(faults), option)
			g.seed()
			status, raw := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data"))
			if status != http.StatusServiceUnavailable || strings.Contains(raw, "10.1.2.3") {
				t.Fatalf("%d %s", status, raw)
			}
			if faults.discards.Load() != 1 || stored(t, g, "proj-1", "photos", "new.txt") != nil {
				t.Fatalf("discards %d", faults.discards.Load())
			}
		})
	}
}

func TestAFailedDiscardStillAnswersTheOriginalRefusal(t *testing.T) {
	faults := &faultyControl{finishErr: errors.New("control plane down"), failDiscardOnly: true}
	g := newRig(t, withFaults(faults), withStoreTransport(brokenStore{err: errors.New("store down")}))
	g.seed()
	if status, _ := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data")); status != http.StatusServiceUnavailable {
		t.Fatalf("status %d", status)
	}
	if faults.discards.Load() != 1 {
		t.Fatalf("discards %d", faults.discards.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestADeleteObjectsThatTheControlPlaneCannotRunDeletesNothingAndSaysRetry(t *testing.T) {
	g := newRig(t, withFaults(&faultyControl{deleteManyErr: errors.New("control plane down")}))
	g.seed()
	body := `<Delete><Object><Key>hello.txt</Key></Object></Delete>`
	status, raw := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: strings.NewReader(body), length: int64(len(body))})
	if status != http.StatusServiceUnavailable || strings.Contains(raw, "control plane down") {
		t.Fatalf("%d %s", status, raw)
	}
	if stored(t, g, "proj-1", "photos", "hello.txt") == nil {
		t.Fatal("an object was deleted by a call that failed")
	}
}

func TestADeleteObjectsBodyThatIsNotXMLOrIsHugeIsRefusedBeforeAnyDelete(t *testing.T) {
	g := newRig(t)
	g.seed()
	huge := strings.Repeat("a", 4<<20+1)
	for name, body := range map[string]string{"not xml": "{not xml", "empty list": "<Delete></Delete>", "over the body cap": huge} {
		status, raw := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: strings.NewReader(body), length: int64(len(body))})
		if status != http.StatusBadRequest || !strings.Contains(raw, "MalformedXML") {
			t.Errorf("%s: %d %.200s", name, status, raw)
		}
	}
	if stored(t, g, "proj-1", "photos", "hello.txt") == nil {
		t.Fatal("a refused delete removed an object")
	}
}

func TestADeleteObjectsWithoutALengthIsRefused(t *testing.T) {
	g := newRig(t)
	g.seed()
	status, _ := g.do(t, http.MethodPost, rawPut{path: "/photos?delete", keyID: allKeyID, secret: allSecret, payloadHash: unsignedPayload, body: strings.NewReader("<Delete/>"), length: -1})
	if status < 400 {
		t.Fatalf("status %d", status)
	}
}

func TestAPutWhoseLinkIsNotAURLStagesNothingAndSaysRetry(t *testing.T) {
	faults := &faultyControl{linkOverride: "http://[::1"}
	g := newRig(t, withFaults(faults))
	g.seed()
	status, _ := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data"))
	if status != http.StatusServiceUnavailable || faults.discards.Load() != 1 || g.world.stagedCount() != 0 {
		t.Fatalf("status %d discards %d", status, faults.discards.Load())
	}
}

func TestAStoreThatAnswersYesWithoutTakingTheWholeBodyDoesNotCountAsStaged(t *testing.T) {
	faults := &faultyControl{}
	ok := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	})
	g := newRig(t, withFaults(faults), withStoreTransport(ok))
	g.seed()
	status, _ := g.put(t, "/photos/new.txt", unsignedPayload, []byte("data"))
	if status == http.StatusOK || faults.discards.Load() != 1 || stored(t, g, "proj-1", "photos", "new.txt") != nil {
		t.Fatalf("status %d discards %d", status, faults.discards.Load())
	}
}

func TestTheControlPlaneAnsweringAnErrorToAConfirmOrABatchDeleteIsPassedOn(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer down.Close()
	control, err := s3gateway.NewHTTPControl(down.URL, func() (string, error) { return "token", nil })
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := control.FinishPut(context.Background(), wire.PutDoneRequest{AccessKeyID: "k"}); err == nil || reply != nil {
		t.Errorf("FinishPut = %v, %v", reply, err)
	}
	if reply, err := control.DeleteMany(context.Background(), wire.DeleteManyRequest{AccessKeyID: "k"}); err == nil || reply != nil {
		t.Errorf("DeleteMany = %v, %v", reply, err)
	}
}
