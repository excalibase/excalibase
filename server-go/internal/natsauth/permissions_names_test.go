package natsauth

import (
	"slices"
	"strings"
	"testing"
)

const (
	namesStreamInfo = "$JS.API.STREAM.INFO.KV_WATCHER_PG_NAMES"
	namesKeyPrefix  = "$KV.WATCHER_PG_NAMES.documentdb.cdc."
	namesDirectGet  = "$JS.API.DIRECT.GET.KV_WATCHER_PG_NAMES.$KV.WATCHER_PG_NAMES.documentdb.cdc."
)

// subjectCovered reports whether any allowed pattern admits the subject, with
// NATS' own rules: "*" is one token, a trailing ">" is one or more.
func subjectCovered(allowed []string, subject string) bool {
	return slices.ContainsFunc(allowed, func(pattern string) bool { return subjectMatches(pattern, subject) })
}

func subjectMatches(pattern, subject string) bool {
	want := strings.Split(pattern, ".")
	have := strings.Split(subject, ".")
	for i, token := range want {
		if token == ">" {
			return len(have) > i
		}
		if i >= len(have) || (token != "*" && token != have[i]) {
			return false
		}
	}
	return len(want) == len(have)
}

func TestTenantWatcherKeepsItsNamesMapUnderItsOwnProjectKeys(t *testing.T) {
	perms := permsOrFatal(t, TenantWatcherPrincipal("alpha"))

	for _, subject := range []string{
		namesStreamInfo,
		namesKeyPrefix + "alpha.cdc_documentdb",
		namesDirectGet + "alpha.cdc_documentdb",
	} {
		if !subjectCovered(perms.Publish, subject) {
			t.Errorf("a watcher must reach %q, allowed %v", subject, perms.Publish)
		}
	}
}

func TestTenantWatcherCannotTouchAnotherProjectsNamesMap(t *testing.T) {
	perms := permsOrFatal(t, TenantWatcherPrincipal("alpha"))

	for _, subject := range []string{
		namesKeyPrefix + "beta.cdc_documentdb",
		namesDirectGet + "beta.cdc_documentdb",
		namesKeyPrefix + "alpha.cdc_documentdb.spam",
		namesDirectGet + "alpha.cdc_documentdb.spam",
		namesKeyPrefix + "alpha.another_slot",
		namesKeyPrefix + "alpha-two.cdc_documentdb",
		namesDirectGet + "alpha-two.cdc_documentdb",
		"$KV.WATCHER_PG_NAMES.alpha.cdc_documentdb",
		"$JS.API.DIRECT.GET.KV_WATCHER_PG_NAMES",
		"$JS.API.DIRECT.GET.KV_WATCHER_PG_NAMES.$KV.WATCHER_PG_NAMES.documentdb.cdc.beta.x",
		"$JS.API.STREAM.CREATE.KV_WATCHER_PG_NAMES",
		"$JS.API.STREAM.DELETE.KV_WATCHER_PG_NAMES",
		"$JS.API.STREAM.PURGE.KV_WATCHER_PG_NAMES",
		"$JS.API.CONSUMER.CREATE.KV_WATCHER_PG_NAMES",
		"$KV.OTHER_BUCKET.documentdb.cdc.alpha.x",
	} {
		if subjectCovered(perms.Publish, subject) {
			t.Errorf("a watcher of alpha must not reach %q, allowed %v", subject, perms.Publish)
		}
	}
}

func TestTenantWatchersOfDifferentProjectsShareNoNamesSubject(t *testing.T) {
	alpha := permsOrFatal(t, TenantWatcherPrincipal("alpha"))
	beta := permsOrFatal(t, TenantWatcherPrincipal("beta"))

	for _, subject := range alpha.Publish {
		if strings.HasPrefix(subject, "$KV.WATCHER_PG_NAMES.") && slices.Contains(beta.Publish, subject) {
			t.Errorf("names key subject %q shared between projects", subject)
		}
	}
}
