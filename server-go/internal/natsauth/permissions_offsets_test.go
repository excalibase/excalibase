package natsauth

import "testing"

const (
	offsetsStreamInfo = "$JS.API.STREAM.INFO.KV_WATCHER_MYSQL_OFFSETS"
	offsetsKeyPrefix  = "$KV.WATCHER_MYSQL_OFFSETS.cdc."
	offsetsDirectGet  = "$JS.API.DIRECT.GET.KV_WATCHER_MYSQL_OFFSETS.$KV.WATCHER_MYSQL_OFFSETS.cdc."
)

func TestTenantWatcherKeepsItsMysqlOffsetUnderItsOwnProjectKeys(t *testing.T) {
	perms := permsOrFatal(t, TenantWatcherPrincipal("alpha"))

	for _, subject := range []string{
		offsetsStreamInfo,
		offsetsKeyPrefix + "alpha.shop",
		offsetsKeyPrefix + "alpha.shop.seeded",
		offsetsDirectGet + "alpha.shop",
	} {
		if !subjectCovered(perms.Publish, subject) {
			t.Errorf("a watcher must reach %q, allowed %v", subject, perms.Publish)
		}
	}
}

func TestTenantWatcherCannotTouchAnotherProjectsMysqlOffset(t *testing.T) {
	perms := permsOrFatal(t, TenantWatcherPrincipal("alpha"))

	for _, subject := range []string{
		offsetsKeyPrefix + "beta.shop",
		offsetsDirectGet + "beta.shop",
		offsetsKeyPrefix + "alpha-two.shop",
		offsetsDirectGet + "alpha-two.shop",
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
