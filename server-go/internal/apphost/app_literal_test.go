package apphost

import (
	"reflect"
	"testing"
)

func TestOpaqueNames_AreTheSecretAndReferenceVariables(t *testing.T) {
	value := "x"
	env := []EnvVar{
		{Name: "A", Kind: KindLiteral, Value: &value},
		{Name: "B", Kind: KindSecret},
		{Name: "C", Kind: KindReference},
	}
	if got := OpaqueNames(env); !reflect.DeepEqual(got, []string{"B", "C"}) {
		t.Fatalf("got %v", got)
	}
}
