package handler

import (
	"net/http"
	"strings"
	"testing"
)

// An address is at most 254 bytes; a longer one could register but never sign in by address.
func TestIsValidEmailBoundsTheLengthAt254Bytes(t *testing.T) {
	const domain = "@example.com"
	atLimit := strings.Repeat("a", maxEmailBytes-len(domain)) + domain
	if len(atLimit) != 254 || !isValidEmail(atLimit) {
		t.Fatalf("a %d-byte address must be accepted", len(atLimit))
	}
	if over := "a" + atLimit; len(over) != 255 || isValidEmail(over) {
		t.Fatalf("a %d-byte address must be refused", len(over))
	}
}

func TestRegister_RefusesAnAddressOver254BytesAsInvalid(t *testing.T) {
	f := newSignupFixture(false)
	over := strings.Repeat("a", 255-len("@example.com")) + "@example.com"
	if w := postRegister(f.h, "longmail", over); w.Code != http.StatusBadRequest {
		t.Fatalf("255 bytes: got %d %s, want the normal 400", w.Code, w.Body.String())
	}
	atLimit := strings.Repeat("b", 254-len("@example.com")) + "@example.com"
	if w := postRegister(f.h, "longmail", atLimit); w.Code != http.StatusCreated {
		t.Fatalf("254 bytes: got %d %s, want it accepted", w.Code, w.Body.String())
	}
}
