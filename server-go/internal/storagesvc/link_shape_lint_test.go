package storagesvc

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// The link-shape lint (EXC-1076): no path may hand a customer a link that names
// the object store. These checks hold the structure that makes that so; the
// answers themselves are checked in internal/handler (TestNoStorageAnswerNamesTheObjectStore).

// Nothing on the ObjectStore interface, or on the client that implements it, mints
// a link for a customer: presigning is for the platform's own network only.
func TestNoCustomerLinkIsMintedByTheObjectStore(t *testing.T) {
	forbidden := regexp.MustCompile(`^(Signed|Public|Presign)`)
	for name, typ := range map[string]reflect.Type{
		"ObjectStore": reflect.TypeOf((*ObjectStore)(nil)).Elem(),
		"*R2Client":   reflect.TypeOf(&R2Client{}),
	} {
		for i := 0; i < typ.NumMethod(); i++ {
			if m := typ.Method(i).Name; forbidden.MatchString(m) {
				t.Errorf("%s has %s: a customer link must come from the LinkSigner, on our own host", name, m)
			}
		}
	}
}

// Presigning calls live only in the internal signers (the S3 gateway's read and
// write links and multipart part links), which never leave the platform's network.
func TestPresignCallsAreOnlyInTheInternalSigners(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	presign := regexp.MustCompile(`\.(PresignGetObject|PresignPutObject|PresignUploadPart)\(`)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, fn := range strings.Split(string(src), "\nfunc ")[1:] {
			if presign.MatchString(fn) && !strings.HasPrefix(fn, "(r *R2Client) Internal") {
				name, _, _ := strings.Cut(fn, "{")
				t.Errorf("%s: %q presigns for a link that is not internal", file, strings.TrimSpace(name))
			}
		}
	}
}
