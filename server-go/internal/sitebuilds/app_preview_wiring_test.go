package sitebuilds

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

type fakeKV struct {
	data   map[string]map[string]string
	putErr error
}

func (f *fakeKV) Put(path string, data map[string]string) error {
	if f.putErr != nil {
		return f.putErr
	}
	f.data[path] = data
	return nil
}

func (f *fakeKV) Delete(path string) error {
	delete(f.data, path)
	return nil
}

func TestVaultPreviewSecrets_KeepsTheValueAtItsRefAndRemovesIt(t *testing.T) {
	kv := &fakeKV{data: map[string]map[string]string{}}
	secrets := NewVaultPreviewSecrets(kv)
	ref := apphost.AppPreviewSecretRef("p1", "a1", "KEY")
	if err := secrets.PutPreviewSecret(ref, "v"); err != nil || kv.data[ref.Path][ref.Key] != "v" {
		t.Fatalf("%v %v", err, kv.data)
	}
	if err := secrets.DeletePreviewSecret(ref); err != nil || len(kv.data) != 0 {
		t.Fatalf("%v %v", err, kv.data)
	}
	kv.putErr = errors.New("down")
	if err := secrets.PutPreviewSecret(ref, "v"); err == nil {
		t.Fatal("a failed write was swallowed")
	}
}

func TestPreviewVariablesFrom_AnswersTheConnectionsSetOrNone(t *testing.T) {
	bed, _ := variablesBed(t)
	ctx := context.Background()
	reader := NewPreviewVariables(bed.store)
	got, err := reader.PreviewVariables(ctx, testProject, testApp)
	if err != nil || len(got) != 0 {
		t.Fatalf("no set yet: %v %v", got, err)
	}
	if _, err := bed.service.SetAppPreviewVariables(ctx, testProject, testApp, []PreviewVariableInput{{Name: "LOG_LEVEL", From: apphost.PreviewFromApp}}); err != nil {
		t.Fatal(err)
	}
	got, err = reader.PreviewVariables(ctx, testProject, testApp)
	if err != nil || len(got) != 1 || got[0].Name != "LOG_LEVEL" {
		t.Fatalf("%v %v", got, err)
	}
	none, err := reader.PreviewVariables(ctx, testProject, "no-such-app")
	if err != nil || len(none) != 0 {
		t.Fatalf("an app with no connection has no variables, not an error: %v %v", none, err)
	}
}
