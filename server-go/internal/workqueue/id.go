package workqueue

import (
	"crypto/rand"
	"fmt"
)

// idAlphabet is base32, the shape the runtime's ids.ts produces.
const idAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// randRead is the entropy source, replaceable in tests.
var randRead = rand.Read

// NewID produces a 30-character base32 token.
func NewID() (string, error) {
	var buf [30]byte
	if _, err := randRead(buf[:]); err != nil {
		// A guessable id is worse than no id: refuse rather than fall back to
		// anything derived from the clock.
		return "", fmt.Errorf("generate task id: %w", err)
	}
	for i, b := range buf {
		buf[i] = idAlphabet[int(b)&31]
	}
	return string(buf[:]), nil
}
