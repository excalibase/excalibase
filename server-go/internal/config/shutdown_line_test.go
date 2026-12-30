package config

import (
	"testing"
	"time"
)

// A sign-in may wait 10 s for its turn (EXC-1419); a stopping pod must give it
// that and the check after it.
func TestTheShutdownGraceOutlastsTheSignInLine(t *testing.T) {
	if defaultShutdownTimeout < 15*time.Second {
		t.Fatalf("a stopping pod gives %s, shorter than a sign-in may take", defaultShutdownTimeout)
	}
}
