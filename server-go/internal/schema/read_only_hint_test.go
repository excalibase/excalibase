package schema

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lib/pq"
)

func TestAWriteRefusedByAReadOnlyDatabaseSaysHowToGoOn(t *testing.T) {
	refused := &pq.Error{Code: "25006", Message: "cannot execute INSERT in a read-only transaction"}
	got := userMessage(fmt.Errorf("apply: %w", refused))
	if !strings.Contains(got, refused.Message) || !strings.Contains(got, "SET TRANSACTION READ WRITE") {
		t.Fatalf("message %q", got)
	}
	other := userMessage(errors.New("boom"))
	if other != "boom" {
		t.Fatalf("another error was changed: %q", other)
	}
}
