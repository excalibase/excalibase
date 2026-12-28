package mcpserver

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type heldAudit struct {
	release chan struct{}
	written chan error
}

func (h heldAudit) LogAudit(ctx context.Context, _ *domain.AuditEntry) error {
	<-h.release
	h.written <- ctx.Err()
	return nil
}

// EXC-1368: a tool's answer does not wait for the database, and its audit row is
// still written once the database answers again.
func TestRecord_AnAuditWriteNobodyAnswersDoesNotHoldTheAnswer(t *testing.T) {
	sink := heldAudit{release: make(chan struct{}), written: make(chan error, 1)}
	env := newEnv(nil, sink, Settings{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.record(context.Background(), Caller{User: &domain.User{}, Token: &domain.AccessToken{}}, "invoke_function", "p", "", nil)
	}()
	select {
	case <-done:
	case <-time.After(auditWait + 2*time.Second):
		t.Fatal("the answer still waits")
	}
	close(sink.release)
	select {
	case err := <-sink.written:
		if err != nil {
			t.Errorf("the write was cancelled: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the row was never written")
	}
}
