package docperm

import (
	"strings"
	"testing"
)

func TestARefusalNamesTheCollectionTheRoleAndTheOperation(t *testing.T) {
	catalog, err := ParseCatalog("appdb", `[{"name":"orders"}]`)
	if err != nil {
		t.Fatal(err)
	}
	err = catalog.Check("appdb.ghost", "editor", "update", []byte(`{}`))
	for _, want := range []string{`"ghost"`, "editor", "update", "orders"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v does not mention %q", err, want)
		}
	}
}

func TestACatalogWithNothingDeclaredSaysSo(t *testing.T) {
	catalog, err := ParseCatalog("appdb", `[]`)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.Check("appdb.orders", "user", "select", []byte(`{"filter":{},"columns":"*"}`)); err == nil || !strings.Contains(err.Error(), "none") {
		t.Errorf("err = %v", err)
	}
}

func TestADeclarationThatIsNotUsableIsAnErrorNotAnEmptyCatalog(t *testing.T) {
	for name, declaration := range map[string]string{
		"not a list":    `{"name":"orders"}`,
		"unknown field": `[{"name":"orders","fields":{"x":"blob"}}]`,
		"unknown id":    `[{"name":"orders","id":"uuid"}]`,
	} {
		if _, err := ParseCatalog("appdb", declaration); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestAMissingFilterOrCheckIsNeverReadAsEveryDocument(t *testing.T) {
	catalog, err := ParseCatalog("appdb", `[{"name":"orders","fields":{"owner":"string"}}]`)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"select": `{"columns":"*"}`,
		"insert": `{"columns":"*"}`,
		"delete": `{}`,
	}
	for operation, definition := range cases {
		if err := catalog.Check("appdb.orders", "user", operation, []byte(definition)); err == nil || !strings.Contains(err.Error(), "required") {
			t.Errorf("%s: %v", operation, err)
		}
	}
}

func TestAnUnknownOperationIsRefused(t *testing.T) {
	catalog, _ := ParseCatalog("appdb", `[{"name":"orders"}]`)
	if err := catalog.Check("appdb.orders", "user", "truncate", []byte(`{}`)); err == nil {
		t.Error("accepted")
	}
}
