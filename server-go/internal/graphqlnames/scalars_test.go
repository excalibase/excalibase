package graphqlnames

import "testing"

func TestScalarType(t *testing.T) {
	cases := []struct {
		name, dataType, element, want string
	}{
		{"integer", "integer", "", "Int"},
		{"smallint", "smallint", "", "Int"},
		{"bigint is exact", "bigint", "", "BigInteger"},
		{"serial8", "bigserial", "", "BigInteger"},
		{"numeric is exact decimal", "numeric", "", "BigDecimal"},
		{"real", "real", "", "Float"},
		{"double", "double precision", "", "Float"},
		{"boolean", "boolean", "", "Boolean"},
		{"jsonb", "jsonb", "", "JSON"},
		{"text", "text", "", "String"},
		{"varchar", "character varying", "", "String"},
		{"timestamp", "timestamp with time zone", "", "String"},
		{"mysql int", "int", "", "Int"},
		{"mysql tinyint", "tinyint", "", "Int"},
		{"array of bigint", "ARRAY", "bigint", "[BigInteger]"},
		{"array of text", "ARRAY", "text", "[String]"},
		{"array of json", "ARRAY", "jsonb", "[JSON]"},
		{"udt array", "_int4", "", "[Int]"},
		{"empty", "", "", "String"},
		{"sized numeric", "numeric(12,2)", "", "BigDecimal"},
		{"sized varchar", "character varying(200)", "", "String"},
		{"mysql unsigned bigint", "bigint(20) unsigned", "", "BigInteger"},
		{"interval quirk", "interval", "", "Int"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ScalarType(tc.dataType, tc.element); got != tc.want {
				t.Fatalf("ScalarType(%q,%q) = %q, want %q", tc.dataType, tc.element, got, tc.want)
			}
		})
	}
}

func TestRootFields(t *testing.T) {
	table := RootFields("public", "order_items", false)
	want := RootFieldNames{
		Type: "PublicOrderItems", Query: "publicOrderItems", Connection: "publicOrderItemsConnection",
		Aggregate: "publicOrderItemsAggregate", Subscription: "publicOrderItemsChanges",
		Insert: "createPublicOrderItems", InsertMany: "createManyPublicOrderItems",
		Update: "updatePublicOrderItems", Delete: "deletePublicOrderItems",
	}
	if table != want {
		t.Fatalf("got %+v want %+v", table, want)
	}
	view := RootFields("public", "v", true)
	if view.Insert != "" || view.Update != "" || view.Delete != "" || view.InsertMany != "" {
		t.Fatalf("a view has no mutations: %+v", view)
	}
}

func TestMySQLScalarType(t *testing.T) {
	cases := map[string]string{
		"tinyint(1)":          "Boolean",
		"tinyint(1) unsigned": "Boolean",
		"tinyint(4)":          "Int",
		"enum('a','b')":       "enum('a','b')",
		"bigint(20)":          "BigInteger",
		"varchar(20)":         "String",
	}
	for columnType, want := range cases {
		if got := MySQLScalarType(columnType); got != want {
			t.Errorf("%q: got %q want %q", columnType, got, want)
		}
	}
}
