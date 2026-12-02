package apidiff

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
)

func col(name, dataType string, nullable bool) Column {
	return Column{Name: name, DataType: dataType, Nullable: nullable}
}

func shop() Snapshot {
	return Snapshot{
		Schema: "public",
		Tables: map[string]Table{
			"customers": {Name: "customers", Columns: []Column{col("id", "integer", false), col("email", "text", true)}},
			"orders": {Name: "orders", Columns: []Column{
				col("id", "integer", false), col("customer_id", "integer", true), col("total", "numeric", true)}},
			"order_summary": {Name: "order_summary", View: true, Columns: []Column{col("total", "numeric", true)}},
		},
		Keys: []schema.RelationshipInfo{{ConstraintName: "orders_customer_fk", SourceTable: "orders",
			SourceColumn: "customer_id", TargetTable: "customers", TargetColumn: "id"}},
	}
}

func kinds(findings []Finding) []string {
	var out []string
	for _, f := range findings {
		out = append(out, f.Kind+":"+f.Table+"."+f.Column)
	}
	return out
}

func find(t *testing.T, findings []Finding, kind, table, column string) Finding {
	t.Helper()
	for _, f := range findings {
		if f.Kind == kind && f.Table == table && (f.Column == column || f.Field == column) {
			return f
		}
	}
	t.Fatalf("no %s finding for %s.%s in %v", kind, table, column, kinds(findings))
	return Finding{}
}

func mustContain(t *testing.T, list []string, want ...string) {
	t.Helper()
	for _, item := range want {
		if !slices.Contains(list, item) {
			t.Fatalf("%q missing from %v", item, list)
		}
	}
}

func TestNoOpsNoFindings(t *testing.T) {
	if got := Check(shop(), nil); len(got) != 0 {
		t.Fatalf("got %v", kinds(got))
	}
}

func TestNonBreakingChangesAreSilent(t *testing.T) {
	ops := []Op{
		AddColumn{Table: "orders", Column: Column{Name: "note", DataType: "text", Nullable: true}},
		AddColumn{Table: "orders", Column: Column{Name: "status", DataType: "text", Nullable: false, HasDefault: true}},
		SetColumnType{Table: "orders", Column: "total", DataType: "numeric(12,2)"},
	}
	got := Check(shop(), ops)
	if len(got) != 0 {
		t.Fatalf("got %v", kinds(got))
	}
}

func TestDropTableNamesEveryRootFieldAndEndpoint(t *testing.T) {
	got := Check(shop(), []Op{DropTable{Table: "orders"}})
	f := find(t, got, KindTableDropped, "orders", "")
	mustContain(t, f.GraphQL,
		"Query.publicOrders", "Query.publicOrdersConnection", "Query.publicOrdersAggregate",
		"Subscription.publicOrdersChanges", "Mutation.createPublicOrders", "Mutation.createManyPublicOrders",
		"Mutation.updatePublicOrders", "Mutation.deletePublicOrders", "type PublicOrders")
	mustContain(t, f.REST, "GET /api/v1/orders", "POST /api/v1/orders", "PATCH /api/v1/orders",
		"PUT /api/v1/orders", "DELETE /api/v1/orders")
	// customers loses its array field to orders
	rel := find(t, got, KindRelationRemoved, "customers", "publicOrders")
	mustContain(t, rel.GraphQL, "PublicCustomers.publicOrders")
	mustContain(t, rel.REST, "GET /api/v1/customers?select=*,orders(*)")
}

func TestDropViewHasNoMutations(t *testing.T) {
	got := Check(shop(), []Op{DropTable{Table: "order_summary"}})
	f := find(t, got, KindTableDropped, "order_summary", "")
	mustContain(t, f.GraphQL, "Query.publicOrderSummary")
	if slices.Contains(f.GraphQL, "Mutation.createPublicOrderSummary") {
		t.Fatalf("a view has no mutations: %v", f.GraphQL)
	}
	if !slices.Equal(f.REST, []string{"GET /api/v1/order_summary"}) {
		t.Fatalf("view is read only: %v", f.REST)
	}
}

func TestRenameTableIsReportedAsRename(t *testing.T) {
	got := Check(shop(), []Op{RenameTable{Table: "orders", NewName: "purchases"}})
	f := find(t, got, KindTableRenamed, "orders", "")
	if f.RenamedTo != "purchases" {
		t.Fatalf("RenamedTo = %q", f.RenamedTo)
	}
	mustContain(t, f.GraphQL, "Query.publicOrders")
	// the array field on customers is renamed too
	find(t, got, KindRelationRemoved, "customers", "publicOrders")
	for _, k := range kinds(got) {
		if k == KindColumnDropped+":purchases.id" {
			t.Fatalf("columns follow the rename: %v", kinds(got))
		}
	}
}

func TestDropAndRenameColumn(t *testing.T) {
	got := Check(shop(), []Op{DropColumn{Table: "orders", Column: "total"}})
	f := find(t, got, KindColumnDropped, "orders", "total")
	mustContain(t, f.GraphQL, "PublicOrders.total", "PublicOrdersWhereInput.total", "PublicOrdersOrderByInput.total",
		"PublicOrdersCreateInput.total", "PublicOrdersUpdateInput.total")
	mustContain(t, f.REST, "GET /api/v1/orders?select=total", "GET /api/v1/orders?total=eq.<value>",
		"GET /api/v1/orders?order=total", "POST /api/v1/orders body total", "PATCH /api/v1/orders body total")

	renamed := Check(shop(), []Op{RenameColumn{Table: "orders", Column: "total", NewName: "amount"}})
	r := find(t, renamed, KindColumnRenamed, "orders", "total")
	if r.RenamedTo != "amount" {
		t.Fatalf("RenamedTo = %q", r.RenamedTo)
	}
}

func TestViewColumnHasNoInputs(t *testing.T) {
	f := find(t, Check(shop(), []Op{DropColumn{Table: "order_summary", Column: "total"}}), KindColumnDropped, "order_summary", "total")
	for _, item := range f.GraphQL {
		if item == "PublicOrderSummaryCreateInput.total" {
			t.Fatalf("view has no input: %v", f.GraphQL)
		}
	}
	for _, item := range f.REST {
		if item == "POST /api/v1/order_summary body total" {
			t.Fatalf("view has no writes: %v", f.REST)
		}
	}
}

func TestTypeChangeOnlyWhenGraphQLTypeChanges(t *testing.T) {
	got := Check(shop(), []Op{SetColumnType{Table: "orders", Column: "id", DataType: "bigint"}})
	f := find(t, got, KindTypeChanged, "orders", "id")
	if f.From != "Int" || f.To != "BigInteger" {
		t.Fatalf("from %q to %q", f.From, f.To)
	}
	mustContain(t, f.GraphQL, "PublicOrders.id: Int -> BigInteger")
	same := Check(shop(), []Op{SetColumnType{Table: "customers", Column: "email", DataType: "character varying(200)"}})
	if len(same) != 0 {
		t.Fatalf("text to varchar is the same GraphQL type: %v", kinds(same))
	}
}

func TestNotNullBreaksInsertsThatOmitIt(t *testing.T) {
	got := Check(shop(), []Op{SetNotNull{Table: "orders", Column: "total"}})
	f := find(t, got, KindNotNullAdded, "orders", "total")
	mustContain(t, f.GraphQL, "Mutation.createPublicOrders: input.total is now required")
	mustContain(t, f.REST, "POST /api/v1/orders body total is now required")
}

func TestNotNullWithDefaultOrOnViewIsSilent(t *testing.T) {
	before := shop()
	orders := before.Tables["orders"]
	orders.Columns = []Column{col("id", "integer", false), {Name: "total", DataType: "numeric", Nullable: true, HasDefault: true}}
	before.Tables["orders"] = orders
	if got := Check(before, []Op{SetNotNull{Table: "orders", Column: "total"}}); len(got) != 0 {
		t.Fatalf("a default fills it in: %v", kinds(got))
	}
	if got := Check(shop(), []Op{SetNotNull{Table: "order_summary", Column: "total"}}); len(got) != 0 {
		t.Fatalf("views take no input: %v", kinds(got))
	}
}

func TestAddRequiredColumnWithoutDefaultBreaksInserts(t *testing.T) {
	got := Check(shop(), []Op{AddColumn{Table: "orders", Column: Column{Name: "region", DataType: "text"}}})
	find(t, got, KindNotNullAdded, "orders", "region")
}

func TestDropForeignKeyRemovesBothRelationshipFields(t *testing.T) {
	got := Check(shop(), []Op{DropForeignKey{Table: "orders", Constraint: "orders_customer_fk"}})
	obj := find(t, got, KindRelationRemoved, "orders", "publicCustomer")
	mustContain(t, obj.REST, "GET /api/v1/orders?select=*,customers(*)")
	find(t, got, KindRelationRemoved, "customers", "publicOrders")
}

func TestDropColumnUnderForeignKeyRemovesRelationship(t *testing.T) {
	got := Check(shop(), []Op{DropColumn{Table: "orders", Column: "customer_id"}})
	find(t, got, KindColumnDropped, "orders", "customer_id")
	find(t, got, KindRelationRemoved, "orders", "publicCustomer")
	find(t, got, KindRelationRemoved, "customers", "publicOrders")
}

func TestRenamedForeignKeyColumnIsKeptButFieldRenames(t *testing.T) {
	got := Check(shop(), []Op{RenameColumn{Table: "orders", Column: "customer_id", NewName: "buyer_id"}})
	find(t, got, KindColumnRenamed, "orders", "customer_id")
	find(t, got, KindRelationRemoved, "orders", "publicCustomer")
}

func TestOpsApplyInOrderAndFindingsAreSorted(t *testing.T) {
	got := Check(shop(), []Op{
		RenameColumn{Table: "orders", Column: "total", NewName: "amount"},
		DropColumn{Table: "orders", Column: "amount"},
	})
	f := find(t, got, KindColumnDropped, "orders", "total")
	if f.Column != "total" {
		t.Fatalf("reported under the name clients know: %q", f.Column)
	}
	again := Check(shop(), []Op{DropTable{Table: "orders"}, DropColumn{Table: "customers", Column: "email"}})
	if !slices.IsSorted(kinds(again)) {
		t.Fatalf("not sorted: %v", kinds(again))
	}
}

func TestUnknownTargetsAreIgnored(t *testing.T) {
	got := Check(shop(), []Op{DropTable{Table: "nope"}, DropColumn{Table: "orders", Column: "nope"},
		SetNotNull{Table: "nope", Column: "x"}, RenameTable{Table: "nope", NewName: "x"}})
	if len(got) != 0 {
		t.Fatalf("got %v", kinds(got))
	}
}

func TestNonDefaultSchemaNamesTheProfile(t *testing.T) {
	before := shop()
	before.Schema = "sales"
	before.Profile = "sales"
	f := find(t, Check(before, []Op{DropTable{Table: "orders"}}), KindTableDropped, "orders", "")
	mustContain(t, f.GraphQL, "Query.salesOrders")
	mustContain(t, f.REST, "GET /api/v1/orders (Accept-Profile: sales)")
}

func TestMySQLTypesFollowTheEngine(t *testing.T) {
	snap := Snapshot{Schema: "shop", MySQL: true, Tables: map[string]Table{"t": {Name: "t", Columns: []Column{
		{Name: "flag", DataType: "tinyint(1)", Nullable: true}, {Name: "kind", DataType: "enum('a','b')", Nullable: true}}}}}
	got := Check(snap, []Op{SetColumnType{Table: "t", Column: "flag", DataType: "tinyint(4)"},
		SetColumnType{Table: "t", Column: "kind", DataType: "enum('a')"}})
	find(t, got, KindTypeChanged, "t", "flag")
	find(t, got, KindTypeChanged, "t", "kind")
	same := Check(snap, []Op{SetColumnType{Table: "t", Column: "flag", DataType: "tinyint(1)"}})
	if len(same) != 0 {
		t.Fatalf("tinyint(1) stays Boolean: %v", kinds(same))
	}
}

func TestPostgresEnumLabelsAreTheType(t *testing.T) {
	snap := Snapshot{Schema: "public", Tables: map[string]Table{"t": {Name: "t", Columns: []Column{
		{Name: "mood", DataType: "USER-DEFINED", Udt: "mood", Labels: "a,b", Nullable: true}}}}}
	if got := snap.graphqlType(snap.Tables["t"].Columns[0]); got != "enum mood(a,b)" {
		t.Fatalf("got %q", got)
	}
}
