package natsauth

import (
	"strings"
	"testing"
)

const (
	offsetsStreamInfo = "$JS.API.STREAM.INFO.KV_WATCHER_MYSQL_OFFSETS"
	offsetsKeyPrefix  = "$KV.WATCHER_MYSQL_OFFSETS.cdc."
	offsetsDirectGet  = "$JS.API.DIRECT.GET.KV_WATCHER_MYSQL_OFFSETS.$KV.WATCHER_MYSQL_OFFSETS.cdc."
)

func mysqlWatcherPerms(t *testing.T, project string, schemas ...string) Permissions {
	t.Helper()
	perms, err := TenantWatcherPermissions(project, testStream, schemas...)
	if err != nil {
		t.Fatalf("TenantWatcherPermissions(%q, %v): %v", project, schemas, err)
	}
	return perms
}

func TestMysqlWatcherKeepsItsOffsetUnderItsTwoExactKeys(t *testing.T) {
	perms := mysqlWatcherPerms(t, "alpha", "shop")

	for _, subject := range []string{
		offsetsStreamInfo,
		offsetsKeyPrefix + "alpha.shop",
		offsetsKeyPrefix + "alpha.shop.seeded",
		offsetsDirectGet + "alpha.shop",
		offsetsDirectGet + "alpha.shop.seeded",
	} {
		if !subjectCovered(perms.Publish, subject) {
			t.Errorf("a watcher must reach %q, allowed %v", subject, perms.Publish)
		}
	}
}

func TestMysqlWatcherCannotFillTheOffsetsBucket(t *testing.T) {
	perms := mysqlWatcherPerms(t, "alpha", "shop")

	for _, subject := range []string{
		offsetsKeyPrefix + "alpha.junk1",
		offsetsKeyPrefix + "alpha.shop.junk",
		offsetsKeyPrefix + "alpha.shop.seeded.junk",
		offsetsKeyPrefix + "alpha.other",
		offsetsDirectGet + "alpha.junk1",
		offsetsKeyPrefix + "beta.shop",
		offsetsDirectGet + "beta.shop",
		offsetsKeyPrefix + "alpha-two.shop",
		"$KV.WATCHER_MYSQL_OFFSETS.alpha.shop",
		"$JS.API.STREAM.CREATE.KV_WATCHER_MYSQL_OFFSETS",
		"$JS.API.STREAM.DELETE.KV_WATCHER_MYSQL_OFFSETS",
		"$JS.API.CONSUMER.CREATE.KV_WATCHER_MYSQL_OFFSETS",
	} {
		if subjectCovered(perms.Publish, subject) {
			t.Errorf("a watcher of alpha must not reach %q, allowed %v", subject, perms.Publish)
		}
	}
}

func TestMysqlWatcherWithoutASchemaGetsNoOffsetKeys(t *testing.T) {
	perms := permsOrFatal(t, TenantWatcherPrincipal("alpha"))

	if subjectCovered(perms.Publish, offsetsKeyPrefix+"alpha.shop") {
		t.Errorf("a watcher with no declared schema reaches an offset key: %v", perms.Publish)
	}
}

func TestEveryDeclaredSchemaGetsItsOwnExactKeys(t *testing.T) {
	perms := mysqlWatcherPerms(t, "alpha", "shop", "billing.v2")

	for _, key := range []string{"alpha.shop", "alpha.billing.v2", "alpha.billing.v2.seeded"} {
		if !subjectCovered(perms.Publish, offsetsKeyPrefix+key) {
			t.Errorf("missing offset key %q in %v", key, perms.Publish)
		}
	}
}

// The watcher turns anything outside [A-Za-z0-9_.=/-] into "_" before it names the key, so a schema with a wildcard or a
// space still has an exact key, and no granted offset subject may carry a wildcard.
func TestASchemaWithWildcardsOrSpacesGrantsOnlyTheKeyTheWatcherWrites(t *testing.T) {
	perms := mysqlWatcherPerms(t, "alpha", "a*b", "c>d", "e f")

	for _, subject := range perms.Publish {
		if strings.Contains(subject, "WATCHER_MYSQL_OFFSETS.cdc.alpha") && strings.ContainsAny(subject, "*>") {
			t.Errorf("granted offset subject %q has a wildcard", subject)
		}
	}
	for _, key := range []string{"alpha.a_b", "alpha.c_d", "alpha.e_f"} {
		if !subjectCovered(perms.Publish, offsetsKeyPrefix+key) {
			t.Errorf("missing offset key %q in %v", key, perms.Publish)
		}
	}
	if subjectCovered(perms.Publish, offsetsKeyPrefix+"alpha.zzz") {
		t.Error("a wildcard schema widened the grant")
	}
}

func TestSchemasThatCannotBeASubjectAreRefused(t *testing.T) {
	for _, schema := range []string{"", ".", "a..b", ".a", "a."} {
		if _, err := TenantWatcherPermissions("alpha", testStream, schema); err == nil {
			t.Errorf("schema %q accepted, want refusal", schema)
		}
	}
}
