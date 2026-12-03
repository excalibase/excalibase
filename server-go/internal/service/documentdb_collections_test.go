package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-930: a DocumentDB project declares its collections; the engine never
// samples them. Declaring files the declaration and, where the project's engine
// record exists, puts the same text into it.

func (h *mongoUsersHarness) declare(collections string) error {
	return h.svc.DeclareDocumentCollections(context.Background(), mongoProject, collections)
}

func TestDeclaringCollectionsFilesThemAndReadsThemBack(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatalf("declare: %v", err)
	}
	got, err := h.svc.DeclaredDocumentCollections(mongoProject)
	if err != nil || got != ordersCollection {
		t.Fatalf("got %q err %v", got, err)
	}
	if got, err := h.svc.DeclaredDocumentCollections("proj-nothing"); err != nil || got != "" {
		t.Errorf("a project that declared nothing: %q %v", got, err)
	}
}

func TestDeclaringCollectionsPutsThemIntoAnExistingRecordAndNothingElse(t *testing.T) {
	h := newMongoUsersHarness(t)
	path := documentRecordVaultPath(mongoProject)
	h.vault.data[path] = map[string]string{"engine": "documentdb", "host": "h", "password": "kept", "collections": "[]"}
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	record := h.vault.data[path]
	if record["collections"] != ordersCollection || record["password"] != "kept" || record["host"] != "h" {
		t.Errorf("record = %v", redactPassword(record))
	}
}

func TestDeclaringCollectionsMakesNoRecord(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(ordersCollection); err != nil {
		t.Fatal(err)
	}
	if _, err := h.vault.Get(documentRecordVaultPath(mongoProject)); err == nil {
		t.Error("a declaration invented a record and its login")
	}
}

func TestOnlyADocumentDBProjectDeclaresCollections(t *testing.T) {
	h := newMongoUsersHarness(t)
	inst, _ := h.store.FindByProjectID(mongoProject)
	inst.DocumentDB = false
	// DocumentDB is fixed at creation, so the row is replaced rather than updated.
	if err := h.store.Delete(mongoProject); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Create(inst); err != nil {
		t.Fatal(err)
	}
	if err := h.declare(ordersCollection); !errors.Is(err, ErrNotDocumentDBProject) {
		t.Fatalf("err = %v", err)
	}
	if err := h.svc.DeclareDocumentCollections(context.Background(), "proj-unknown", ordersCollection); err == nil {
		t.Fatal("an unknown project declared collections")
	}
}

func TestInvalidCollectionDeclarationsAreRefusedAndFileNothing(t *testing.T) {
	cases := map[string]string{
		"not json":                `orders`,
		"not an array":            `{"name":"orders"}`,
		"no name":                 `[{"fields":{"a":"string"}}]`,
		"bad name":                `[{"name":"or ders"}]`,
		"name with a dot":         `[{"name":"a.b"}]`,
		"name starts digit":       `[{"name":"1orders"}]`,
		"duplicate":               `[{"name":"a"},{"name":"a"}]`,
		"unknown key":             `[{"name":"a","permissions":"*"}]`,
		"unknown id type":         `[{"name":"a","id":"uuid"}]`,
		"unknown field type":      `[{"name":"a","fields":{"x":"blob"}}]`,
		"field type not text":     `[{"name":"a","fields":{"x":1}}]`,
		"fields not object":       `[{"name":"a","fields":["x"]}]`,
		"item not object":         `["a"]`,
		"too many":                manyCollections(maxDeclaredCollections + 1),
		"name over 63":            `[{"name":"a` + strings.Repeat("b", 63) + `"}]`,
		"field named id":          `[{"name":"a","fields":{"id":"string"}}]`,
		"field bad name":          `[{"name":"a","fields":{"x-y":"string"}}]`,
		"relation no to":          `[{"name":"a","relations":{"r":{"field":"x"}}}]`,
		"relation both ways":      `[{"name":"a","relations":{"r":{"to":"a","field":"x","mappedBy":"y"}}}]`,
		"relation neither":        `[{"name":"a","relations":{"r":{"to":"a"}}}]`,
		"array with mappedBy":     `[{"name":"a","relations":{"r":{"to":"a","mappedBy":"y","array":true}}}]`,
		"relation unknown key":    `[{"name":"a","relations":{"r":{"to":"a","field":"x","cascade":true}}}]`,
		"one: field not declared": `[{"name":"a","relations":{"r":{"to":"b","field":"x"}}},{"name":"b"}]`,
		"one: wrong kind":         `[{"name":"a","fields":{"x":"string"},"relations":{"r":{"to":"b","field":"x"}}},{"name":"b"}]`,
		"many: declared":          `[{"name":"a","fields":{"x":"objectId"},"relations":{"r":{"to":"b","field":"x","array":true}}},{"name":"b"}]`,
		"back: not declared":      `[{"name":"a","relations":{"r":{"to":"b","mappedBy":"x"}}},{"name":"b"}]`,
		"back: wrong kind":        `[{"name":"a","id":"string","relations":{"r":{"to":"b","mappedBy":"x"}}},{"name":"b","fields":{"x":"objectId"}}]`,
		"null":                    `null`,
		"case clash":              `[{"name":"orders"},{"name":"Orders"}]`,
		"built-in name":           `[{"name":"query"}]`,
		"built-in JSON":           `[{"name":"jSON"}]`,
		"built-in String":         `[{"name":"string"}]`,
		"byId clash":              `[{"name":"a"},{"name":"aById"}]`,
		"derived type clash":      `[{"name":"orders"},{"name":"ordersWhere"}]`,
		"relation to nothing":     `[{"name":"a","relations":{"r":{"to":"ghost","field":"x"}}}]`,
		"relation as a field":     `[{"name":"a","fields":{"r":"string"},"relations":{"r":{"to":"a","field":"x"}}}]`,
		"relations not map":       `[{"name":"a","relations":["r"]}]`,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			h := newMongoUsersHarness(t)
			if err := h.declare(text); !errors.Is(err, ErrDocumentCollectionsInvalid) {
				t.Fatalf("err = %v", err)
			}
			if got, _ := h.svc.DeclaredDocumentCollections(mongoProject); got != "" {
				t.Errorf("a refused declaration was filed: %q", got)
			}
		})
	}
}

func TestValidCollectionDeclarationsAreAccepted(t *testing.T) {
	cases := []string{
		`[]`,
		`[{"name":"orders","fields":{"customerId":"objectId"}}]`,
		`[{"name":"orders","id":"string","fields":{"a":"string","b":"objectId","c":"int","d":"long","e":"double","f":"boolean","g":"datetime"}}]`,
		`[{"name":"orders","fields":{"customerId":"objectId"},"relations":{"customer":{"to":"users","field":"customerId"}}},{"name":"users","fields":{"name":"string"}}]`,
		`[{"name":"a` + strings.Repeat("b", 62) + `"}]`,
		`[{"name":"users","relations":{"orders":{"to":"orders","mappedBy":"customerId"},"tags":{"to":"orders","field":"orderIds","array":true}}},{"name":"orders","fields":{"customerId":"objectId"}}]`,
	}
	for _, text := range cases {
		h := newMongoUsersHarness(t)
		if err := h.declare(text); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

func TestCollectionDeclarationNeedsTheVault(t *testing.T) {
	h := newMongoUsersHarness(t)
	h.svc.SetVault(nil)
	if err := h.declare(ordersCollection); !errors.Is(err, ErrMongoUsersUnavailable) {
		t.Fatalf("err = %v", err)
	}
	_ = domain.NoCollections
}

// manyCollections declares n collections with names of their own.
func manyCollections(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf(`{"name":"c%d"}`, i)
	}
	return "[" + strings.Join(names, ",") + "]"
}

func TestExactlyTheMostCollectionsAreAccepted(t *testing.T) {
	h := newMongoUsersHarness(t)
	if err := h.declare(manyCollections(maxDeclaredCollections)); err != nil {
		t.Fatalf("%d collections: %v", maxDeclaredCollections, err)
	}
}

func TestOnlyAnActiveDocumentProjectIsDeclaredForAndNothingIsFiledOtherwise(t *testing.T) {
	h := newMongoUsersHarness(t)
	inst, err := h.svc.GetInstance(mongoProject)
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = string(domain.StatusPaused)
	if err := h.store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := h.declare(ordersCollection); err == nil {
		t.Fatal("a project that is not active was declared for")
	}
	if got, _ := h.svc.DeclaredDocumentCollections(mongoProject); got != "" {
		t.Errorf("a refused declaration was filed: %q", got)
	}
}
